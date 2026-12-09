// SPDX-License-Identifier: BUSL-1.1

package application

import (
	"context"
	"strings"
	"testing"

	"github.com/Koten-ai-org/zeus_client_golang/config"
	"github.com/Koten-ai-org/zeus_client_golang/domain"
	"github.com/Koten-ai-org/zeus_client_golang/ports"
)

func collectObserver(obs *Observer) (events *[]string, payloads *[]map[string]any) {
	var ev []string
	var pl []map[string]any
	obs.OnAny(func(event string, data map[string]any) error {
		ev = append(ev, event)
		pl = append(pl, data)
		return nil
	})
	return &ev, &pl
}

func ctxIDs(t *testing.T, data map[string]any) (turn, chat, trace string) {
	t.Helper()
	ctxm, ok := data["ctx"].(map[string]any)
	if !ok {
		t.Fatalf("ctx %T", data["ctx"])
	}
	turn, _ = ctxm["turn.id"].(string)
	chat, _ = ctxm["chat.id"].(string)
	trace, _ = ctxm["trace_id"].(string)
	if turn == "" || chat == "" || trace == "" {
		t.Fatalf("ctx ids %+v", ctxm)
	}
	return turn, chat, trace
}

func TestOneToolHopReachesPolicyEmitsNineEvents(t *testing.T) {
	args := returnArgs(nil)
	args["steps"] = []any{}
	args["turn_complete"] = true
	llm := &scriptedLLM{script: []any{ports.LlmResponse{
		ToolCalls: []map[string]any{tc("pipeline", args, "c1")},
		Usage:     map[string]any{"prompt_tokens": 11, "completion_tokens": 7},
	}}}
	body := map[string]any{
		"turn_complete": true,
		"summary":       "Pipe done.",
		"result":        map[string]any{"items": []any{map[string]any{"name": "IPA"}}},
		"calls": []any{map[string]any{
			"name":      "pipeline",
			"resources": map[string]any{"heap_alloc_bytes": 52428800},
		}},
	}
	zeus := &scriptedZeus{results: map[string]ports.VerbHopResult{
		"pipeline": {
			OK: true, StatusCode: 200, ReqID: "req-pipe", Body: body,
			HasBytes: true, BytesIn: 21, BytesOut: 34,
		},
	}}
	obs := NewObserver()
	events, payloads := collectObserver(obs)
	result := RunAgentTurn(context.Background(), TurnRequest{
		Message:  "run",
		Tools:    []map[string]any{pipelineTool},
		Settings: config.ClientSettings{AIProcessResult: false, MaxRounds: 4},
	}, RunAgentTurnOpts{
		LLM: llm, Zeus: zeus, Observer: obs, Middleware: &MiddlewareChain{},
	})
	want := []string{
		EventRunStart,
		EventContractStatus,
		EventRoundStart,
		EventAIResponse,
		EventToolCallPlanned,
		EventZeusResult,
		EventRoundEnd,
		EventPolicyDecision,
		EventFinalAnswer,
	}
	if strings.Join(*events, ",") != strings.Join(want, ",") {
		t.Fatalf("events %v status %s err %v answer %q", *events, result.Status, result.Err, result.Answer)
	}
	if result.Status != TurnOK || result.Err != nil {
		t.Fatalf("status %s err %v", result.Status, result.Err)
	}
	byName := map[string]map[string]any{}
	for i, name := range *events {
		byName[name] = (*payloads)[i]
		turn, chat, trace := ctxIDs(t, (*payloads)[i])
		if turn != result.Debug.TurnID || chat != result.Debug.ChatID || trace != result.Debug.TraceID {
			t.Fatalf("%s ctx turn=%s chat=%s trace=%s debug %+v", name, turn, chat, trace, result.Debug)
		}
		if _, ok := (*payloads)[i]["contract_hash"]; ok {
			t.Fatalf("invented contract_hash on %s", name)
		}
		if _, ok := (*payloads)[i]["memory.heap_bytes"]; ok {
			t.Fatalf("invented memory.heap_bytes on %s", name)
		}
	}
	if byName[EventRunStart]["has_prior_turns"] != false {
		t.Fatalf("prior %v", byName[EventRunStart])
	}
	if _, ok := byName[EventContractStatus]["contract_id"]; ok {
		t.Fatal("empty contract_id must be omitted")
	}
	if _, ok := byName[EventContractStatus]["status"]; ok {
		t.Fatal("empty status must be omitted")
	}
	ai := byName[EventAIResponse]
	if asIntAny(ai["tokens.input"]) != 11 || asIntAny(ai["tokens.output"]) != 7 {
		t.Fatalf("tokens %v", ai)
	}
	resp, _ := ai["response"].(map[string]any)
	if asIntAny(resp["tool_calls"]) != 1 {
		t.Fatalf("response %v", ai["response"])
	}
	planned := byName[EventToolCallPlanned]
	if planned["name"] != "pipeline" {
		t.Fatalf("planned %v", planned)
	}
	pargs, _ := planned["args"].(map[string]any)
	if pargs["summary"] != "Found two beers in Tampa." {
		t.Fatalf("args %v", pargs)
	}
	zr := byName[EventZeusResult]
	if zr["name"] != "pipeline" || zr["req_id"] != "req-pipe" || asIntAny(zr["status"]) != 200 {
		t.Fatalf("zeus %v", zr)
	}
	if asIntAny(zr["bytes.in"]) != 21 || asIntAny(zr["bytes.out"]) != 34 {
		t.Fatalf("bytes %v", zr)
	}
	if asIntAny(zr["duration_ms"]) < 0 {
		t.Fatalf("duration %v", zr["duration_ms"])
	}
	if _, ok := zr["duration_ms"]; !ok {
		t.Fatal("duration_ms")
	}
	if _, ok := zr["result_text"].(string); !ok {
		t.Fatalf("result_text %T", zr["result_text"])
	}
	rj, ok := zr["result_json"].(map[string]any)
	if !ok || rj["summary"] != "Pipe done." {
		t.Fatalf("result_json %v", zr["result_json"])
	}
	end := byName[EventRoundEnd]
	if asIntAny(end["round"]) != 1 || end["answer_ready"] != true {
		t.Fatalf("round_end %v", end)
	}
	dec := byName[EventPolicyDecision]
	if dec["policy"] != "answer" {
		t.Fatalf("policy %v", dec)
	}
	if _, ok := dec["flags"].(map[string]bool); !ok {
		t.Fatalf("flags %T", dec["flags"])
	}
	if _, ok := dec["hooks_jailbreak_score"].(float64); !ok {
		t.Fatalf("score %T", dec["hooks_jailbreak_score"])
	}
	fin := byName[EventFinalAnswer]
	if fin["answer"] != result.Answer || strings.Contains(asString(fin["answer"]), "wish_i_knew") {
		t.Fatalf("final %v answer %q", fin["answer"], result.Answer)
	}
}

func TestObserverOmitsUnknownTelemetryAndPolicy(t *testing.T) {
	obs := NewObserver()
	events, payloads := collectObserver(obs)
	result := RunAgentTurn(context.Background(), TurnRequest{Message: "hi"}, RunAgentTurnOpts{
		LLM:      &scriptedLLM{script: []any{ports.LlmResponse{Content: "Hello from Zeus."}}},
		Observer: obs,
	})
	if result.Status != TurnOK {
		t.Fatalf("status %s", result.Status)
	}
	want := []string{EventRunStart, EventContractStatus, EventRoundStart, EventAIResponse, EventRoundEnd, EventFinalAnswer}
	if strings.Join(*events, ",") != strings.Join(want, ",") {
		t.Fatalf("events %v", *events)
	}
	ai := (*payloads)[3]
	if _, ok := ai["tokens.input"]; ok {
		t.Fatalf("tokens invented %v", ai)
	}
	if _, ok := ai["tokens.output"]; ok {
		t.Fatalf("tokens invented %v", ai)
	}

	obs2 := NewObserver()
	events2, payloads2 := collectObserver(obs2)
	zeus := &scriptedZeus{results: map[string]ports.VerbHopResult{
		"find": {OK: true, StatusCode: 200, Body: map[string]any{"result": map[string]any{"items": []any{}}}},
	}}
	RunAgentTurn(context.Background(), TurnRequest{
		Message:  "find",
		Tools:    []map[string]any{findTool},
		Settings: config.ClientSettings{AIProcessResult: false},
	}, RunAgentTurnOpts{LLM: &scriptedLLM{script: []any{ports.LlmResponse{ToolCalls: []map[string]any{
		tc("find", map[string]any{"entity_type": "Beer"}, "c1"),
	}}}}, Zeus: zeus, Observer: obs2, Middleware: &MiddlewareChain{}})
	var zr map[string]any
	for i, name := range *events2 {
		if name == EventZeusResult {
			zr = (*payloads2)[i]
		}
		if name == EventPolicyDecision {
			t.Fatal("policy without layer A")
		}
	}
	if zr == nil {
		t.Fatalf("no zeus_result in %v", *events2)
	}
	if _, ok := zr["bytes.in"]; ok {
		t.Fatal("bytes.in without HasBytes")
	}
	if _, ok := zr["bytes.out"]; ok {
		t.Fatal("bytes.out without HasBytes")
	}
	if _, ok := zr["memory.heap_bytes"]; ok {
		t.Fatal("memory.heap_bytes")
	}
	if _, ok := zr["req_id"]; ok {
		t.Fatalf("empty req_id must be omitted: %v", zr)
	}
}

func TestObserverLLMErrorSkipsAIResponse(t *testing.T) {
	obs := NewObserver()
	events, _ := collectObserver(obs)
	result := RunAgentTurn(context.Background(), TurnRequest{Message: "q"}, RunAgentTurnOpts{
		LLM: &scriptedLLM{script: []any{
			domain.NewLLM(domain.CodeAgentLLMRequestFailed, "llm", domain.WithMessage("boom")),
		}},
		Observer: obs,
	})
	if result.Status != TurnError || result.Err == nil || result.Err.Code != domain.CodeAgentLLMRequestFailed {
		t.Fatalf("%+v", result.Err)
	}
	if result.Err.Code == domain.CodeObserverHandlerError {
		t.Fatal("turn is 080001")
	}
	joined := strings.Join(*events, ",")
	if strings.Contains(joined, EventAIResponse) {
		t.Fatalf("ai_response on LLM error: %v", *events)
	}
	if !strings.Contains(joined, EventRoundStart) || !strings.Contains(joined, EventRoundEnd) {
		t.Fatalf("round not closed: %v", *events)
	}
}

func TestObserverContractStatusOmitsEmpty(t *testing.T) {
	obs := NewObserver()
	var got []map[string]any
	obs.On(EventContractStatus, func(event string, data map[string]any) error {
		got = append(got, data)
		return nil
	})
	var prior []bool
	obs.On(EventRunStart, func(event string, data map[string]any) error {
		v, _ := data["has_prior_turns"].(bool)
		prior = append(prior, v)
		return nil
	})
	RunAgentTurn(context.Background(), TurnRequest{
		Message: "hi",
		PriorMessages: []map[string]any{
			{"role": "user", "content": "earlier"},
		},
		Session: &domain.SessionHandle{SessionID: "sess-1", ContractID: "ctr-9", ContractStatus: "bound"},
	}, RunAgentTurnOpts{
		LLM:      &scriptedLLM{script: []any{ports.LlmResponse{Content: "ok"}}},
		Observer: obs,
	})
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if len(prior) != 1 || !prior[0] {
		t.Fatalf("has_prior_turns %v", prior)
	}
	if got[0]["contract_id"] != "ctr-9" || got[0]["status"] != "bound" {
		t.Fatalf("%v", got[0])
	}
	if _, ok := got[0]["contract_hash"]; ok {
		t.Fatal("contract_hash")
	}

	got = nil
	RunAgentTurn(context.Background(), TurnRequest{
		Message: "hi",
		Session: &domain.SessionHandle{SessionID: "sess-2"},
	}, RunAgentTurnOpts{
		LLM:      &scriptedLLM{script: []any{ports.LlmResponse{Content: "ok"}}},
		Observer: obs,
	})
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if _, ok := got[0]["contract_id"]; ok {
		t.Fatal("empty contract_id")
	}
	if _, ok := got[0]["status"]; ok {
		t.Fatal("empty status")
	}
	if len(prior) != 2 || prior[1] {
		t.Fatalf("second turn prior %v", prior)
	}
}

func TestObserverFinalAnswerIsPeeled(t *testing.T) {
	dump := "```\n" +
		`summary: "Peeled salon answer."` + "\n" +
		"confidence: med\n" +
		`query_decomposition: {"intent": "x"}` + "\n" +
		`decomposition: {"targets": []}` + "\n" +
		"policy_action: answer\n" +
		`wish_i_knew: [{"gap": "secret"}]` + "\n" +
		"```"
	obs := NewObserver()
	var answers []string
	obs.On(EventFinalAnswer, func(event string, data map[string]any) error {
		answers = append(answers, asString(data["answer"]))
		return nil
	})
	result := RunAgentTurn(context.Background(), TurnRequest{
		Message:  "q",
		Tools:    []map[string]any{returnTool},
		Settings: config.ClientSettings{AIProcessResult: true, MaxRounds: 3},
	}, RunAgentTurnOpts{
		LLM: &scriptedLLM{script: []any{
			ports.LlmResponse{ToolCalls: []map[string]any{tc("return", returnArgs(map[string]any{"summary": "Bag summary."}), "c1")}},
			ports.LlmResponse{Content: dump},
		}},
		Zeus:     &scriptedZeus{},
		Observer: obs,
	})
	if result.Answer != "Peeled salon answer." {
		t.Fatalf("answer %q", result.Answer)
	}
	if len(answers) != 1 || answers[0] != result.Answer || strings.Contains(answers[0], "wish_i_knew") {
		t.Fatalf("final %q", answers)
	}
}

func TestObserverHandlerMutationAndPanicDoesNotChangeTurn(t *testing.T) {
	const marker = "TOOLJSON_MARKER_IPA"
	var infoLines []string
	logf := func(level, msg string, attrs map[string]any) {
		if strings.EqualFold(level, "info") {
			infoLines = append(infoLines, msg+" "+mustJSON(attrs))
		}
	}
	obs := NewObserver()
	obs.OnAny(func(event string, data map[string]any) error {
		if event == EventToolCallPlanned {
			args, _ := data["args"].(map[string]any)
			args["limit"] = 999
			args["extra"] = "nope"
			data["name"] = "search"
		}
		if event == EventZeusResult {
			if m, ok := data["result_json"].(map[string]any); ok {
				m["tampered"] = true
			}
			data["result_text"] = "tampered"
		}
		panic("observer blew up")
	})
	zeus := &scriptedZeus{results: map[string]ports.VerbHopResult{
		"find": {OK: true, StatusCode: 200, ReqID: "req-find", Body: map[string]any{"marker": marker}},
	}}
	result := RunAgentTurn(context.Background(), TurnRequest{
		Message:  "q",
		Tools:    []map[string]any{findTool},
		Settings: config.ClientSettings{AIProcessResult: false},
	}, RunAgentTurnOpts{
		LLM: &scriptedLLM{script: []any{ports.LlmResponse{ToolCalls: []map[string]any{
			tc("find", map[string]any{"entity_type": "Beer", "limit": 1}, "c1"),
		}}}},
		Zeus:       zeus,
		Observer:   obs,
		Middleware: &MiddlewareChain{},
		Log:        logf,
	})
	if result.Err != nil && result.Err.Code == domain.CodeObserverHandlerError {
		t.Fatal("turn failed as 080001")
	}
	if result.Status != TurnOK || result.Err != nil {
		t.Fatalf("status %s err %v", result.Status, result.Err)
	}
	if len(zeus.calls) != 1 || zeus.calls[0].Verb != "find" {
		t.Fatalf("calls %+v", zeus.calls)
	}
	if asIntAny(zeus.calls[0].Body["limit"]) != 1 || zeus.calls[0].Body["entity_type"] != "Beer" {
		t.Fatalf("body %v", zeus.calls[0].Body)
	}
	if _, ok := zeus.calls[0].Body["extra"]; ok {
		t.Fatal("observer wrote the verb body")
	}
	var toolText string
	for _, m := range result.Messages {
		if asString(m["role"]) == "tool" && asString(m["name"]) == "find" {
			toolText = asString(m["content"])
		}
	}
	if !strings.Contains(toolText, marker) || strings.Contains(toolText, "tampered") || strings.Contains(toolText, "999") {
		t.Fatalf("tool message %q", toolText)
	}
	for _, line := range infoLines {
		if strings.Contains(line, marker) || strings.Contains(line, `"limit"`) {
			t.Fatalf("tool JSON at INFO: %s", line)
		}
	}
}

func TestNilObserverEmitsNothing(t *testing.T) {
	result := RunAgentTurn(context.Background(), TurnRequest{Message: "hi"}, RunAgentTurnOpts{
		LLM:      &scriptedLLM{script: []any{ports.LlmResponse{Content: "Hello from Zeus."}}},
		Observer: nil,
	})
	if result.Status != TurnOK || result.Answer != "Hello from Zeus." {
		t.Fatalf("%s %q", result.Status, result.Answer)
	}
	if result.Err != nil && result.Err.Code == domain.CodeObserverHandlerError {
		t.Fatal(result.Err)
	}
}
