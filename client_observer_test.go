// SPDX-License-Identifier: BUSL-1.1

package zeusclient

import (
	"context"
	"testing"

	"github.com/Koten-ai-org/zeus_client_golang/api"
	"github.com/Koten-ai-org/zeus_client_golang/application"
	"github.com/Koten-ai-org/zeus_client_golang/config"
	"github.com/Koten-ai-org/zeus_client_golang/ports"
)

type observerStubLLM struct {
	resp ports.LlmResponse
}

func (s observerStubLLM) Complete(context.Context, ports.LlmRequest) (ports.LlmResponse, error) {
	return s.resp, nil
}

func observerClient(t *testing.T, llm ports.LlmPort, zeus ports.ZeusPort) *Client {
	t.Helper()
	c, err := New(Options{
		Env:  map[string]string{},
		LLM:  llm,
		Zeus: zeus,
		Config: &config.RuntimeConfig{
			Settings: config.ClientSettings{MaxRounds: 2, Mode: "analytics"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestObserverSamePointerAndRunTurnFiresIt(t *testing.T) {
	c := observerClient(t, observerStubLLM{resp: ports.LlmResponse{Content: "Hello from Zeus."}}, nil)
	first := c.Observer()
	second := c.Observer()
	if first == nil || first != second {
		t.Fatal("Observer() pointer")
	}
	var events []string
	first.On(application.EventRunStart, func(event string, data map[string]any) error {
		events = append(events, event)
		ctxm, _ := data["ctx"].(map[string]any)
		if ctxm["turn.id"] == "" || ctxm["chat.id"] == "" || ctxm["trace_id"] == "" {
			t.Fatalf("ctx %v", data["ctx"])
		}
		return nil
	})
	res, err := c.Agent().RunTurn(context.Background(), "hi", api.RunTurnParams{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "Hello from Zeus." {
		t.Fatalf("answer %q", res.Answer)
	}
	if len(events) != 1 || events[0] != application.EventRunStart {
		t.Fatalf("events %v", events)
	}
	if c.Observer() != first {
		t.Fatal("Agent() replaced the registry")
	}

	c2 := observerClient(t, observerStubLLM{resp: ports.LlmResponse{Content: "ok"}}, nil)
	agent := c2.Agent()
	obs := c2.Observer()
	n := 0
	obs.On(application.EventFinalAnswer, func(event string, data map[string]any) error {
		n++
		if data["answer"] != "ok" {
			t.Fatalf("answer %v", data["answer"])
		}
		return nil
	})
	if _, err := agent.RunTurn(context.Background(), "hi", api.RunTurnParams{}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("final_answer fires %d", n)
	}
}

func TestDirectZeusDoesNotEmitObserver(t *testing.T) {
	hop := &fakeZeusHop{hop: ports.VerbHopResult{
		OK: true, StatusCode: 200, ReqID: "req-direct", Body: map[string]any{"ok": true},
	}}
	c := observerClient(t, nil, hop)
	n := 0
	c.Observer().OnAny(func(string, map[string]any) error {
		n++
		return nil
	})
	_, err := c.Zeus().Find(context.Background(), map[string]any{"entity_type": "Beer"}, api.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("direct zeus emitted %d events", n)
	}
	if hop.n.Load() != 1 {
		t.Fatalf("hops %d", hop.n.Load())
	}
}
