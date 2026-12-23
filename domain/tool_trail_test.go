// SPDX-License-Identifier: BUSL-1.1

package domain

import (
	"strings"
	"testing"
)

func TestErrorClassFor(t *testing.T) {
	if ErrorClassFor(true, 200, "") != "" {
		t.Fatal("ok")
	}
	if ErrorClassFor(false, 409, "") != "contract_mismatch" {
		t.Fatal("409")
	}
	if ErrorClassFor(false, 400, "") != "do_not_retry_same_args" {
		t.Fatal("400")
	}
	if ErrorClassFor(false, 429, "") != "retryable_later" {
		t.Fatal("429")
	}
	if ErrorClassFor(false, 0, "timeout waiting") != "retryable_later" {
		t.Fatal("timeout")
	}
	if ErrorClassFor(false, 500, "") != "zeus_error" {
		t.Fatal("500")
	}
}

func TestTrailEntryAndRender(t *testing.T) {
	entry := TrailEntryFromHop(map[string]any{
		"ok": false, "status": 409, "verb": "find", "req_id": "req-409", "url": "/v2/x/find",
	}, 1, false)
	if entry["error_class"] != "contract_mismatch" || entry["req_id"] != "req-409" {
		t.Fatalf("%v", entry)
	}
	if entry["l0"] != "zeus.find" {
		t.Fatalf("l0 %v", entry["l0"])
	}
	snip := RenderTrailInject([]map[string]any{entry}, 16)
	if !strings.Contains(snip, TrailHeading) || !strings.Contains(snip, "req_id=req-409") {
		t.Fatalf("%s", snip)
	}
}

func TestModelFacingLineOmitsReqID(t *testing.T) {
	entry := TrailEntryFromHop(map[string]any{
		"ok": false, "status": 409, "verb": "search", "req_id": "req-409",
	}, 1, false)
	line := ModelFacingLine(entry)
	if line != "1. zeus.search fail hint=do_not_retry_same_args" {
		t.Fatalf("%s", line)
	}
	if strings.Contains(line, "req-409") || strings.Contains(line, TrailHeading) {
		t.Fatalf("model line %s", line)
	}
}
