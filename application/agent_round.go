// SPDX-License-Identifier: BUSL-1.1

package application

import (
	"context"
	"strings"

	"github.com/Koten-ai-org/zeus_client_golang/config"
	"github.com/Koten-ai-org/zeus_client_golang/domain"
	"github.com/Koten-ai-org/zeus_client_golang/ports"
)

// turnLoop is the mutable state one agent round reads and writes.
type turnLoop struct {
	answer           string
	exitKind         string
	messages         []map[string]any
	notes            []string
	hops             []map[string]any
	steps            []map[string]any
	trail            []map[string]any
	lastReturnArgs   map[string]any
	lastTerminateVia string
	insight          *insightApplied
	roundsDone       int
}

// roundIn is the per-iteration input that the turn loop does not reassign.
type roundIn struct {
	rnd           int
	maxRounds     int
	settings      config.ClientSettings
	req           TurnRequest
	tools         []map[string]any
	chatID        string
	turnID        string
	mw            *MiddlewareChain
	mwCtx         *MiddlewareContext
	crawl         crawlEmit
	emit          func(level, msg string, attrs map[string]any)
	zeus          ports.ZeusPort
	llm           ports.LlmPort
	rewind        bool
	aiProcess     bool
	chatSessionID string
	briefSha12    string
	miniSha12     string
	insightSpec   *domain.InsightOutput
}

// roundExit tells the turn loop to stop, fail the turn, or continue.
// round_end is emitted by runOneRound on every return. answer_ready is
// true only when this round produced the turn's answer.
type roundExit struct {
	stop    bool
	llmErr  *domain.Error
	loopErr error
}

// runOneRound is one LLM ↔ Zeus iteration. round_end fires once on the way out.
func runOneRound(ctx context.Context, cur *turnLoop, in roundIn) (ex roundExit) {
	answerReady := false
	defer func() {
		in.crawl.roundEnd(in.rnd, answerReady)
	}()
	in.crawl.roundStart(in.rnd)
	cur.roundsDone = in.rnd
	in.mwCtx.Round = in.rnd

	remaining := in.maxRounds - in.rnd
	if remaining <= in.settings.ForceReturnRoundsLeft && in.rnd > 1 {
		cur.notes = append(cur.notes, "force_return: remaining="+itoa(remaining)+" <= "+itoa(in.settings.ForceReturnRoundsLeft))
		cur.messages = append(cur.messages, map[string]any{
			"role": "user",
			"content": "SYSTEM: Round budget nearly exhausted. " +
				"Terminate now with the return tool (required four fields).",
		})
	}
	in.mw.BeforeLLM(in.mwCtx, cur.messages)
	cur.notes = append(cur.notes, in.mwCtx.takeNotes()...)

	temp := 0.0
	llmResp, llmErr := in.llm.Complete(ctx, ports.LlmRequest{
		Messages:    cloneMessageSlice(cur.messages),
		Model:       in.req.Model,
		Tools:       cloneToolSlice(in.tools),
		Temperature: &temp,
		ConvID:      in.chatID,
	})
	if llmErr != nil {
		derr := llmErrAsDomain(llmErr)
		cur.notes = append(cur.notes, "llm_error: "+string(derr.Code))
		cur.steps = append(cur.steps, map[string]any{
			"round": in.rnd, "type": "llm_error", "code": string(derr.Code),
		})
		// Round started; a failed Complete is not an ai_response.
		ex.llmErr = derr
		return
	}
	in.mw.AfterLLM(in.mwCtx, map[string]any{
		"content":    llmResp.Content,
		"tool_calls": llmResp.ToolCalls,
		"usage":      llmResp.Usage,
	})
	cur.notes = append(cur.notes, in.mwCtx.takeNotes()...)

	toolCalls := append([]map[string]any{}, llmResp.ToolCalls...)
	if len(toolCalls) == 0 {
		if env := domain.ParsePipelineEnvelope(llmResp.Content); env != nil &&
			in.zeus != nil && catalogToolNames(in.tools)["pipeline"] &&
			!in.mwCtx.boolData("hooks_must_refuse") {
			toolCalls = []map[string]any{syntheticPipelineCall(env)}
			cur.notes = append(cur.notes, "recovered pipeline envelope from model content as pipeline tool call")
		}
	}
	names := make([]any, 0, len(toolCalls))
	for _, tc := range toolCalls {
		names = append(names, toolCallName(tc))
	}
	usage := map[string]any{}
	if llmResp.Usage != nil {
		usage = llmResp.Usage
	}
	cur.steps = append(cur.steps, map[string]any{
		"round": in.rnd, "type": "llm", "tool_calls": names, "usage": usage,
	})
	in.crawl.aiResponse(in.rnd, llmResp.Usage, len(toolCalls))

	if len(toolCalls) == 0 {
		cur.answer = strings.TrimSpace(llmResp.Content)
		if cur.answer == "" {
			cur.answer = "(model returned no content)"
		}
		cur.messages = append(cur.messages, map[string]any{"role": "assistant", "content": cur.answer})
		cur.exitKind = "direct"
		answerReady = true
		ex.stop = true
		return
	}

	asst := map[string]any{
		"role":       "assistant",
		"content":    nil,
		"tool_calls": cloneToolSlice(toolCalls),
	}
	if strings.TrimSpace(llmResp.Content) != "" {
		asst["content"] = llmResp.Content
	}
	cur.messages = append(cur.messages, asst)

	if in.zeus == nil {
		cur.notes = append(cur.notes, "zeus port missing; cannot execute tools")
		cur.answer = "Zeus port not configured for tool calls"
		cur.exitKind = "error"
		answerReady = true
		ex.stop = true
		return
	}

	outcome, execErr := executeToolCalls(ctx, executeToolOpts{
		toolCalls:     toolCalls,
		messages:      &cur.messages,
		zeus:          in.zeus,
		target:        in.req.Target,
		mode:          in.settings.Mode,
		middleware:    in.mw,
		mwCtx:         in.mwCtx,
		roundN:        in.rnd,
		chatID:        in.chatID,
		turnID:        in.turnID,
		forceTrace:    in.settings.ForceTrace,
		rewind:        in.rewind,
		chatSessionID: in.chatSessionID,
		briefSha12:    in.briefSha12,
		miniSha12:     in.miniSha12,
		notes:         &cur.notes,
		logf:          in.emit,
		crawl:         in.crawl,
	})
	if execErr != nil {
		ex.loopErr = execErr
		cur.hops = append(cur.hops, outcome.Hops...)
		cur.steps = append(cur.steps, outcome.Steps...)
		return
	}
	cur.hops = append(cur.hops, outcome.Hops...)
	for _, hop := range outcome.Hops {
		empty := asBoolMap(hop["ok"]) && isEmptyJSONValue(hop["snippet"])
		cur.trail = append(cur.trail, domain.TrailEntryFromHop(hop, len(cur.trail)+1, empty))
		// ZCG-47: one user line per hop. Do not splice ZEUS_TOOL_TRAIL
		// onto messages[0]; that changes the system prefix every round.
		if in.settings.ToolTrailEnabled && in.settings.ToolTrailInject && len(cur.trail) <= toolTrailCap(in.settings) {
			cur.messages = append(cur.messages, map[string]any{
				"role":    "user",
				"content": domain.ModelFacingLine(cur.trail[len(cur.trail)-1]),
			})
		}
	}
	cur.steps = append(cur.steps, outcome.Steps...)
	cur.notes = append(cur.notes, in.mwCtx.takeNotes()...)
	cur.notes = appendJailbreakHitNote(cur.notes, in.mwCtx)
	if outcome.ReturnArgs != nil {
		cur.lastReturnArgs = outcome.ReturnArgs
	}
	if outcome.TerminateVia != "" {
		cur.lastTerminateVia = outcome.TerminateVia
	}

	if outcome.ReturnSeen {
		terminal := strings.TrimSpace(outcome.TerminalSummary)
		if in.aiProcess {
			if in.mwCtx.boolData("hooks_must_refuse") {
				cur.notes = append(cur.notes, "jailbreak.abort_turn")
				cur.answer = ""
				cur.exitKind = "hooks_refuse"
			} else {
				hop := runInsightAfterReturn(ctx, in.llm, &cur.messages, in.req.Model, in.chatID, &cur.notes, &cur.steps, in.rnd, in.insightSpec, terminal, in.mwCtx, in.settings.AppOutputOnError, in.emit)
				if hop.fallbackToTerminal {
					cur.answer = strings.TrimSpace(hop.answer)
					if cur.answer == "" {
						cur.answer = terminal
					}
					cur.exitKind = "insight"
				} else {
					cur.answer = hop.answer
					cur.exitKind = hop.exitKind
				}
				cur.insight = hop.applied
			}
			cur.notes = append(cur.notes, "ai_process_result=true after terminating Zeus tool; insight synthesis")
		} else {
			cur.answer = terminal
			if cur.answer != "" && !recentAssistantHas(cur.messages, cur.answer) {
				cur.messages = append(cur.messages, map[string]any{"role": "assistant", "content": cur.answer})
			}
			cur.exitKind = "cheap_terminal"
			cur.notes = append(cur.notes, "ai_process_result=false after terminate; cheap terminal envelope")
		}
		answerReady = true
		ex.stop = true
		return
	}
	if !in.aiProcess && outcome.ToolsWithPayload > 0 {
		candidate := strings.TrimSpace(outcome.ToolArgSummary)
		if in.mwCtx.boolData("hooks_must_refuse") {
			cur.notes = append(cur.notes, "jailbreak.cheap_path_leak")
			cur.answer = ""
			cur.exitKind = "hooks_refuse"
			answerReady = true
			ex.stop = true
			return
		}
		cur.answer = candidate
		if cur.answer == "" {
			cur.answer = CheapFinalStaticAnswer
		}
		if !recentAssistantHas(cur.messages, cur.answer) {
			cur.messages = append(cur.messages, map[string]any{"role": "assistant", "content": cur.answer})
		}
		cur.exitKind = "cheap_final"
		cur.lastTerminateVia = "cheap_final"
		cur.notes = append(cur.notes, "ai_process_result=false after Zeus data; thin final without second LLM hop")
		answerReady = true
		ex.stop = true
		return
	}
	if in.mwCtx.boolData("hooks_must_refuse") {
		cur.notes = append(cur.notes, "jailbreak.abort_turn")
		cur.exitKind = "hooks_refuse"
		answerReady = true
		ex.stop = true
		return
	}
	return
}

func toolTrailCap(settings config.ClientSettings) int {
	if settings.ToolTrailMaxEntries > 0 {
		return settings.ToolTrailMaxEntries
	}
	return 16
}
