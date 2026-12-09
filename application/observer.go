// SPDX-License-Identifier: BUSL-1.1

package application

import (
	"fmt"
	"strings"
	"sync"

	"github.com/Koten-ai-org/zeus_client_golang/domain"
)

// Crawl event names (API_NOMENCLATURE §5.1). Handlers are read-only.
const (
	EventRunStart        = "run_start"
	EventContractStatus  = "contract_status"
	EventRoundStart      = "round_start"
	EventAIResponse      = "ai_response"
	EventToolCallPlanned = "tool_call_planned"
	EventZeusResult      = "zeus_result"
	EventRoundEnd        = "round_end"
	EventFinalAnswer     = "final_answer"
	EventPolicyDecision  = "policy_decision"
)

// Handler is one crawl callback. A returned error is logged as 080001
// and is not a turn failure. The same function registered twice runs twice.
type Handler func(event string, data map[string]any) error

// Observer is the single read-only registry on a Client.
// Observe copies the payload, runs that event's handlers, then OnAny,
// on the calling goroutine. This package does not import api.
type Observer struct {
	mu      sync.Mutex
	byEvent map[string][]Handler
	any     []Handler
	log     func(level, msg string, attrs map[string]any)
}

// NewObserver returns an empty registry. A nil Observer emits nothing.
func NewObserver() *Observer {
	return &Observer{byEvent: map[string][]Handler{}}
}

// SetLog attaches the runtime logger. Nil clears it. Safe with Observe.
func (o *Observer) SetLog(fn func(level, msg string, attrs map[string]any)) {
	if o == nil {
		return
	}
	o.mu.Lock()
	o.log = fn
	o.mu.Unlock()
}

// On appends handler for one event name.
func (o *Observer) On(event string, handler Handler) {
	if o == nil || handler == nil || event == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.byEvent == nil {
		o.byEvent = map[string][]Handler{}
	}
	o.byEvent[event] = append(o.byEvent[event], handler)
}

// OnAny appends handler for every event. It runs after the event's own handlers.
func (o *Observer) OnAny(handler Handler) {
	if o == nil || handler == nil {
		return
	}
	o.mu.Lock()
	o.any = append(o.any, handler)
	o.mu.Unlock()
}

// Observe dispatches event. It does not return handler failures.
// The handler list is copied under the lock and called outside it.
func (o *Observer) Observe(event string, data map[string]any) {
	if o == nil {
		return
	}
	src := copyPayload(data)
	o.mu.Lock()
	specific := append([]Handler(nil), o.byEvent[event]...)
	anyH := append([]Handler(nil), o.any...)
	logf := o.log
	o.mu.Unlock()
	handlers := append(specific, anyH...)
	for _, handler := range handlers {
		if handler == nil {
			continue
		}
		payload := copyPayload(src)
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					logObserverFailure(logf, event, fmt.Sprintf("%T", rec))
				}
			}()
			if err := handler(event, payload); err != nil {
				logObserverFailure(logf, event, fmt.Sprintf("%T", err))
			}
		}()
	}
}

func logObserverFailure(logf func(level, msg string, attrs map[string]any), event, typ string) {
	if logf == nil {
		return
	}
	if typ == "" {
		typ = "error"
	}
	logf("error", "zeus_client.observer.handler_error", map[string]any{
		"error.code":     domain.CodeObserverHandlerError.String(),
		"error.message":  domain.PublicMessage(domain.CodeObserverHandlerError),
		"error.type":     typ,
		"observer.event": event,
		"result":         "error",
	})
}

func copyPayload(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = copyObserverValue(v)
	}
	return out
}

func copyObserverValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return copyPayload(x)
	case map[string]bool:
		out := make(map[string]bool, len(x))
		for k, b := range x {
			out[k] = b
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(x))
		for k, s := range x {
			out[k] = s
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = copyObserverValue(x[i])
		}
		return out
	case []string:
		return append([]string(nil), x...)
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i := range x {
			out[i] = copyPayload(x[i])
		}
		return out
	default:
		return v
	}
}

// crawlEmit is the one crawl emitter for a turn. It attaches ctx and
// builds each payload. A nil Observer emits nothing.
type crawlEmit struct {
	obs *Observer
	ctx map[string]any
}

func newCrawl(obs *Observer, turnID, chatID, traceID string) crawlEmit {
	return crawlEmit{
		obs: obs,
		ctx: map[string]any{
			"turn.id":  turnID,
			"chat.id":  chatID,
			"trace_id": traceID,
		},
	}
}

func (c crawlEmit) emit(event string, data map[string]any) {
	if c.obs == nil {
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	data["ctx"] = c.ctx
	c.obs.Observe(event, data)
}

func (c crawlEmit) runStart(hasPrior bool) {
	c.emit(EventRunStart, map[string]any{"has_prior_turns": hasPrior})
}

func (c crawlEmit) contractStatus(h *domain.SessionHandle) {
	data := map[string]any{}
	if h != nil {
		if id := strings.TrimSpace(h.ContractID); id != "" {
			data["contract_id"] = id
		}
		if st := strings.TrimSpace(h.ContractStatus); st != "" {
			data["status"] = st
		}
	}
	c.emit(EventContractStatus, data)
}

func (c crawlEmit) roundStart(round int) {
	c.emit(EventRoundStart, map[string]any{"round": round})
}

func (c crawlEmit) roundEnd(round int, answerReady bool) {
	c.emit(EventRoundEnd, map[string]any{
		"round":        round,
		"answer_ready": answerReady,
	})
}

func (c crawlEmit) aiResponse(round int, usage map[string]any, toolCalls int) {
	data := map[string]any{
		"round": round,
		"response": map[string]any{
			"tool_calls": toolCalls,
		},
	}
	if usage != nil {
		if v, ok := usage["prompt_tokens"]; ok && v != nil {
			data["tokens.input"] = tokenAsInt(v)
		}
		if v, ok := usage["completion_tokens"]; ok && v != nil {
			data["tokens.output"] = tokenAsInt(v)
		}
	}
	c.emit(EventAIResponse, data)
}

func (c crawlEmit) toolCallPlanned(round int, name string, args map[string]any) {
	if args == nil {
		args = map[string]any{}
	}
	c.emit(EventToolCallPlanned, map[string]any{
		"round": round,
		"name":  name,
		"args":  args,
	})
}

func (c crawlEmit) zeusResult(round int, name string, status, durationMS int, resultText string, resultJSON map[string]any, reqID string, hasBytes bool, bytesIn, bytesOut int) {
	if resultJSON == nil {
		resultJSON = map[string]any{}
	}
	data := map[string]any{
		"round":       round,
		"name":        name,
		"status":      status,
		"duration_ms": durationMS,
		"result_text": resultText,
		"result_json": resultJSON,
	}
	if reqID != "" {
		data["req_id"] = reqID
	}
	if hasBytes {
		data["bytes.in"] = bytesIn
		data["bytes.out"] = bytesOut
	}
	c.emit(EventZeusResult, data)
}

func (c crawlEmit) policyDecision(policy string, flags map[string]bool, score float64) {
	c.emit(EventPolicyDecision, map[string]any{
		"policy":                policy,
		"flags":                 flags,
		"hooks_jailbreak_score": score,
	})
}

func (c crawlEmit) finalAnswer(answer string) {
	c.emit(EventFinalAnswer, map[string]any{"answer": answer})
}
