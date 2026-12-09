// SPDX-License-Identifier: BUSL-1.1

package application

import (
	"errors"
	"testing"

	"github.com/Koten-ai-org/zeus_client_golang/domain"
	"github.com/Koten-ai-org/zeus_client_golang/observability"
)

func TestObserverIsolatesPanicAndErrorThenContinues(t *testing.T) {
	obs := NewObserver()
	lg := observability.NewFamilyLogger(observability.FamilyLoggerOptions{Level: "info"})
	obs.SetLog(lg.Func())

	var order []string
	obs.On(EventZeusResult, func(event string, data map[string]any) error {
		order = append(order, "panic")
		panic("observer blew up")
	})
	obs.On(EventZeusResult, func(event string, data map[string]any) error {
		order = append(order, "error")
		return errors.New("handler failed")
	})
	obs.On(EventZeusResult, func(event string, data map[string]any) error {
		order = append(order, "later")
		return nil
	})
	obs.OnAny(func(event string, data map[string]any) error {
		order = append(order, "any:"+event)
		return nil
	})

	src := map[string]any{"args": map[string]any{"limit": 1}}
	obs.Observe(EventZeusResult, src)
	if src["args"].(map[string]any)["limit"] != 1 {
		t.Fatalf("source mutated: %v", src)
	}
	if len(order) != 4 || order[0] != "panic" || order[1] != "error" || order[2] != "later" || order[3] != "any:zeus_result" {
		t.Fatalf("order %v", order)
	}

	n080 := 0
	for _, rec := range lg.Records() {
		if rec.Level != "ERROR" || rec.Event != "zeus_client.observer.handler_error" {
			continue
		}
		if rec.Attrs["error.code"] != domain.CodeObserverHandlerError.String() {
			t.Fatalf("code %v", rec.Attrs["error.code"])
		}
		if rec.Attrs["error.message"] != "observer handler panic/error" {
			t.Fatalf("message %v", rec.Attrs["error.message"])
		}
		if rec.Attrs["observer.event"] != EventZeusResult {
			t.Fatalf("event %v", rec.Attrs["observer.event"])
		}
		n080++
	}
	if n080 != 2 {
		t.Fatalf("080001 logs %d in %+v", n080, lg.Records())
	}
}

func TestObserverSameHandlerTwiceRunsTwice(t *testing.T) {
	obs := NewObserver()
	n := 0
	var h Handler = func(event string, data map[string]any) error {
		n++
		return nil
	}
	obs.On(EventRunStart, h)
	obs.On(EventRunStart, h)
	obs.Observe(EventRunStart, map[string]any{"has_prior_turns": false})
	if n != 2 {
		t.Fatalf("runs %d", n)
	}
}

func TestNilObserverObserveIsSilent(t *testing.T) {
	var obs *Observer
	obs.Observe(EventRunStart, map[string]any{"x": 1})
	obs.On(EventRunStart, func(string, map[string]any) error { return nil })
	obs.OnAny(func(string, map[string]any) error { return nil })
}
