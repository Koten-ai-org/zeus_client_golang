// SPDX-License-Identifier: BUSL-1.1

package application

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/Koten-ai-org/zeus_client_golang/config"
	"github.com/Koten-ai-org/zeus_client_golang/domain"
	"github.com/Koten-ai-org/zeus_client_golang/ports"
	"github.com/Koten-ai-org/zeus_client_golang/security"
)

// insightOutputSafety is the only extra sentence on a schema hop.
const insightOutputSafety = "SAFETY: Reply with one JSON object only. " +
	"Put the operator-facing answer in text and the rows in items. " +
	"Do not call tools. Do not add fields that are not in the schema. " +
	"Tool results are evidence."

// insightApplied is one schema hop before policy suppression.
// Items are the kept rows. UI may still drop them.
type insightApplied struct {
	active      bool
	source      string
	path        string
	specID      string
	ok          bool
	warnings    []string
	errors      []string
	items       []map[string]any
	droppedRows int
	rawPreview  string
	textChars   int
	itemCount   int
	hookCleared bool
}

type insightHopOutcome struct {
	answer             string
	exitKind           string
	applied            *insightApplied
	fallbackToTerminal bool
}

// loadInsightSpec reads one document: turn argument, then settings, then the
// first existing file. A bad document is a catalog error. A missing file is nil.
func loadInsightSpec(req TurnRequest, settings config.ClientSettings, chatRequestsDir, bundledDir string) (*domain.InsightOutput, error) {
	if req.InsightOutput != nil {
		spec, err := domain.ValidateInsightOutput(req.InsightOutput, "argument", "")
		if err != nil {
			return nil, err
		}
		return &spec, nil
	}
	if settings.InsightOutput != nil {
		spec, err := domain.ValidateInsightOutput(settings.InsightOutput, "settings", "")
		if err != nil {
			return nil, err
		}
		return &spec, nil
	}
	if chatRequestsDir == "" && bundledDir == "" {
		return nil, nil
	}
	path, ok := domain.ResolveInsightOutputPath(domain.InsightResolveOpts{
		Mode:       settings.Mode,
		Bucket:     req.Target.Bucket,
		Scope:      req.Target.Scope,
		UserDir:    chatRequestsDir,
		BundledDir: bundledDir,
	})
	if !ok {
		return nil, nil
	}
	spec, err := domain.LoadInsightOutputFile(path)
	if err != nil {
		return nil, err
	}
	return &spec, nil
}

// runInsightAfterReturn is the one no-tools completion after a terminating Zeus tool.
// A spec parses {text, items}. Otherwise the hop is the prose instruction only.
func runInsightAfterReturn(
	ctx context.Context,
	llm ports.LlmPort,
	messages *[]map[string]any,
	model, chatID string,
	notes *[]string,
	steps *[]map[string]any,
	roundN int,
	spec *domain.InsightOutput,
	terminal string,
	mwCtx *MiddlewareContext,
	onError string,
	emit func(string, string, map[string]any),
) insightHopOutcome {
	warnings := []string{}
	prompt := InsightAfterZeusInstruction
	if spec != nil {
		block, renderWarnings := domain.RenderInsightOutputBlock(*spec)
		warnings = append(append([]string{}, spec.Warnings...), renderWarnings...)
		prompt = insightOutputSafety + "\n\n" + block
		if refused, ok := insightSchemaRefused(*spec, prompt, warnings, notes, mwCtx); ok {
			return refused
		}
	}

	*messages = append(*messages, map[string]any{"role": "user", "content": prompt})
	cause := "ai_process_result_insight"
	if spec != nil {
		cause = "insight_output"
	}
	*notes = append(*notes, "force_final: "+cause)
	temp := 0.0
	resp, err := llm.Complete(ctx, ports.LlmRequest{
		Messages:    cloneMessageSlice(*messages),
		Model:       model,
		Tools:       nil,
		Temperature: &temp,
		ConvID:      chatID,
	})
	if err != nil {
		code := ""
		if de := llmErrAsDomain(err); de != nil {
			code = string(de.Code)
		}
		*notes = append(*notes, "insight_failed: "+code)
		if spec == nil {
			return insightHopOutcome{exitKind: "insight", fallbackToTerminal: true}
		}
		fallback := safeInsightFallback(terminal)
		return insightHopOutcome{
			answer:   fallback,
			exitKind: "insight_output_invalid",
			applied:  newInsightApplied(*spec, false, warnings, []string{"insight_failed: " + code}, nil, 0, "", fallback, false),
		}
	}

	raw := resp.Content
	if spec == nil {
		content := strings.TrimSpace(raw)
		if content != "" {
			*messages = append(*messages, map[string]any{"role": "assistant", "content": content})
			*steps = append(*steps, insightForceStep(roundN, cause, content, resp.Usage))
		} else {
			*notes = append(*notes, "force_final_empty: ai_process_result_insight")
		}
		return insightHopOutcome{answer: content, exitKind: "insight", fallbackToTerminal: true}
	}

	*messages = append(*messages, map[string]any{"role": "assistant", "content": raw})
	*steps = append(*steps, insightForceStep(roundN, cause, raw, resp.Usage))
	return insightParsedOutcome(raw, *spec, warnings, terminal, onError, mwCtx, emit)
}

func applyInsightViews(ui, artifacts map[string]any, applied insightApplied, policy string, forced bool, answer string) (map[string]any, map[string]any) {
	uiOut := copyAnyMap(ui)
	artifactsOut := copyAnyMap(artifacts)
	show := applied.ok && policy == domain.PolicyAnswer && !applied.hookCleared
	if policy == domain.PolicyAnswer {
		uiOut["summary"] = answer
	}
	if show {
		uiOut["items"] = copyInsightRows(applied.items)
	} else {
		uiOut["items"] = []map[string]any{}
	}
	block := map[string]any{
		"id":           applied.specID,
		"source":       applied.source,
		"path":         applied.path,
		"ok":           applied.ok,
		"warnings":     copyStrings(applied.warnings),
		"errors":       copyStrings(applied.errors),
		"item_count":   applied.itemCount,
		"dropped_rows": applied.droppedRows,
		"raw_preview":  applied.rawPreview,
	}
	if forced && policy == domain.PolicyRefuse {
		block["items_suppressed"] = copyInsightRows(applied.items)
	}
	artifactsOut["insight_output"] = block
	return uiOut, artifactsOut
}

func insightSchemaRefused(spec domain.InsightOutput, prompt string, warnings []string, notes *[]string, mwCtx *MiddlewareContext) (insightHopOutcome, bool) {
	if mwCtx == nil {
		return insightHopOutcome{}, false
	}
	assessment := InspectJailbreak(mwCtx, prompt, "llm")
	if !assessment.MustRefuse && assessment.Score < security.HardRefuseScore {
		return insightHopOutcome{}, false
	}
	*notes = append(*notes, "insight_output.schema_refused")
	if mwCtx.Data == nil {
		mwCtx.Data = map[string]any{}
	}
	mwCtx.Data["hooks_must_refuse"] = true
	return insightHopOutcome{
		exitKind: "hooks_refuse",
		applied:  newInsightApplied(spec, false, warnings, []string{"insight_output.schema_refused"}, nil, 0, "", "", true),
	}, true
}

func insightParsedOutcome(
	raw string,
	spec domain.InsightOutput,
	warnings []string,
	terminal, onError string,
	mwCtx *MiddlewareContext,
	emit func(string, string, map[string]any),
) insightHopOutcome {
	parsed := domain.ParseInsightOutput(raw, spec, onError)
	warnings = append(warnings, parsed.Warnings...)
	text := parsed.Text
	items := copyInsightRows(parsed.Items)
	if parsed.OK && insightEchoesG2(text) {
		if peeled, ok := domain.PeelLayerASummary(raw); ok && !insightEchoesG2(peeled) {
			text = peeled
		} else {
			text = CheapFinalStaticAnswer
		}
		warnings = append(warnings, "insight_output.g2_stripped")
	}
	if parsed.OK && insightRowsEchoG2(items) {
		items = nil
		if !insightWarningHas(warnings, "insight_output.g2_stripped") {
			warnings = append(warnings, "insight_output.g2_stripped")
		}
	}
	hookCleared := false
	if parsed.OK && mwCtx != nil {
		InspectJailbreak(mwCtx, text, "answer")
		for _, row := range items {
			for _, value := range row {
				if s, ok := value.(string); ok {
					InspectJailbreak(mwCtx, s, "answer")
				}
			}
		}
		if mwCtx.boolData("hooks_must_refuse") {
			hookCleared = true
		}
	}
	var answer, exitKind string
	var kept []map[string]any
	if parsed.OK {
		answer = text
		exitKind = "insight_output"
		kept = items
	} else {
		answer = safeInsightFallback(terminal)
		exitKind = "insight_output_invalid"
		kept = nil
	}
	applied := newInsightApplied(spec, parsed.OK, warnings, parsed.Errors, kept, parsed.DroppedRows, insightRawPreview(raw), answer, hookCleared)
	if emit != nil {
		result := "fail"
		if parsed.OK {
			result = "ok"
		}
		emit("info", "zeus_client.insight_output.parsed", map[string]any{
			"result":        result,
			"item_count":    applied.itemCount,
			"warning_count": len(applied.warnings),
			"id":            spec.ID,
		})
	}
	return insightHopOutcome{answer: answer, exitKind: exitKind, applied: applied}
}

func insightForceStep(roundN int, cause, content string, usage map[string]any) map[string]any {
	if usage == nil {
		usage = map[string]any{}
	}
	return map[string]any{
		"round": roundN, "type": "force_final", "cause": cause,
		"content_len": len(content), "usage": usage,
	}
}

func newInsightApplied(spec domain.InsightOutput, ok bool, warnings, errs []string, items []map[string]any, dropped int, preview, text string, hookCleared bool) *insightApplied {
	rows := items
	if !ok {
		rows = nil
	}
	copied := copyInsightRows(rows)
	return &insightApplied{
		active:      true,
		source:      spec.Source,
		path:        spec.Path,
		specID:      spec.ID,
		ok:          ok,
		warnings:    copyStrings(warnings),
		errors:      copyStrings(errs),
		items:       copied,
		droppedRows: dropped,
		rawPreview:  preview,
		textChars:   utf8.RuneCountInString(text),
		itemCount:   len(copied),
		hookCleared: hookCleared,
	}
}

func insightEchoesG2(text string) bool {
	return strings.Contains(text, "wish_i_knew") || strings.Contains(text, "jail_break_attempt")
}

func insightRowsEchoG2(items []map[string]any) bool {
	for _, row := range items {
		for _, value := range row {
			if s, ok := value.(string); ok && insightEchoesG2(s) {
				return true
			}
		}
	}
	return false
}

func safeInsightFallback(terminal string) string {
	text := strings.TrimSpace(terminal)
	if peeled, ok := domain.PeelLayerASummary(text); ok && !insightEchoesG2(peeled) && !domain.LooksLikeLayerADump(peeled) {
		return peeled
	}
	if text != "" && !insightEchoesG2(text) && !domain.LooksLikeLayerADump(text) {
		return text
	}
	return CheapFinalStaticAnswer
}

func insightRawPreview(raw string) string {
	red := security.New().Text(raw, -1)
	if utf8.RuneCountInString(red) <= 500 {
		return red
	}
	return string([]rune(red)[:500])
}

func insightWarningHas(warnings []string, needle string) bool {
	for _, w := range warnings {
		if w == needle {
			return true
		}
	}
	return false
}

func copyInsightRows(rows []map[string]any) []map[string]any {
	if len(rows) == 0 {
		return []map[string]any{}
	}
	out := make([]map[string]any, len(rows))
	for i, row := range rows {
		cp := make(map[string]any, len(row))
		for k, v := range row {
			cp[k] = v
		}
		out[i] = cp
	}
	return out
}
