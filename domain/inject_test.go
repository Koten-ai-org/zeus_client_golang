// SPDX-License-Identifier: BUSL-1.1

package domain

import (
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

func catalogWithBrief() map[string]any {
	return map[string]any{
		"messages": []any{
			map[string]any{
				"role": "system",
				"content": "You are a helpful agent.\n\n" +
					"## SCOPE BRIEF\n" +
					"bucket=beer scope=_default\n\n" +
					"## MINI-SCHEMA\n" +
					"Beer: name, abv\n",
			},
		},
		"verbs":    []any{map[string]any{"function": map[string]any{"name": "find", "parameters": map[string]any{}}}},
		"contract": map[string]any{"hash": "md5:placeholder"},
	}
}

func TestSliceBlockAndSHA12(t *testing.T) {
	sys := catalogWithBrief()["messages"].([]any)[0].(map[string]any)["content"].(string)
	brief := SliceBlock(sys, "brief")
	mini := SliceBlock(sys, "mini")
	if !contains(brief, "## SCOPE BRIEF") || contains(brief, "## MINI-SCHEMA") {
		t.Fatalf("brief %q", brief)
	}
	if !contains(mini, "## MINI-SCHEMA") || contains(mini, "## SCOPE BRIEF") {
		t.Fatalf("mini %q", mini)
	}
	if SHA12("") != "" {
		t.Fatal("empty")
	}
	if SHA12(brief) == SHA12(mini) || len(SHA12(brief)) != 12 {
		t.Fatalf("sha %s %s", SHA12(brief), SHA12(mini))
	}
}

func TestSliceBlockRules(t *testing.T) {
	prompt := "## SCOPE BRIEF\nbrief\n\n## Rules\n- (b) two\n- (a) one\n\n## Output request\nfields\n"
	got := SliceBlock(prompt, "rules")
	want := "## Rules\n- (b) two\n- (a) one"
	if got != want {
		t.Fatalf("rules %q", got)
	}
	if strings.Contains(got, "## Output request") || strings.Contains(got, "## SCOPE BRIEF") {
		t.Fatalf("bounds %q", got)
	}
	if SliceBlock("## SCOPE BRIEF\nonly brief\n\n## MINI-SCHEMA\nmini\n", "rules") != "" {
		t.Fatal("absent heading")
	}
	if SliceBlock("", "rules") != "" {
		t.Fatal("empty")
	}
}

func TestInjectProofBagSHA12(t *testing.T) {
	sys := catalogWithBrief()["messages"].([]any)[0].(map[string]any)["content"].(string)
	bag := InjectProofBag(sys, "")
	if !bag.ScopeBrief.Present || !bag.MiniSchema.Present {
		t.Fatalf("%+v", bag)
	}
	if bag.BriefSHA12() != SHA12(SliceBlock(sys, "brief")) {
		t.Fatal("brief sha")
	}
	if bag.MiniSHA12() != SHA12(SliceBlock(sys, "mini")) {
		t.Fatal("mini sha")
	}
	m := bag.Map()
	if m["source"] != "client_llm" {
		t.Fatalf("%v", m)
	}
}

func TestInjectProofBagRulesSlim(t *testing.T) {
	sys := "You are helpful.\n\n## SCOPE BRIEF\nAAA\n\n## MINI-SCHEMA\nBBB\n\n" +
		"## Rules\n- (zeta) last\n- (alpha) café\n\n## Output request\nfield\n"
	rules := map[string]string{
		"zeta":  "last",
		"mid":   "middle",
		"beta":  "b",
		"alpha": "café",
	}
	bag := InjectProofBag(sys, "", FrozenRules{Rules: rules, RulesetID: "rules:abc123"})
	if bag.BriefSHA12() != SHA12(SliceBlock(sys, "brief")) {
		t.Fatal("brief sha")
	}
	if bag.MiniSHA12() != SHA12(SliceBlock(sys, "mini")) {
		t.Fatal("mini sha")
	}
	slice := SliceBlock(sys, "rules")
	m := bag.Map()
	rulesMap, _ := m["rules"].(map[string]any)
	if _, ok := rulesMap["text"]; ok {
		t.Fatal("proof bag omits rules text")
	}
	if rulesMap["present"] != true || rulesMap["chars"] != len([]byte(slice)) {
		t.Fatalf("slim %+v", rulesMap)
	}
	if rulesMap["sha12"] != SHA12(slice) || rulesMap["preview"] != slice {
		t.Fatalf("hash/preview %+v", rulesMap)
	}
	if rulesMap["ruleset_id"] != "rules:abc123" {
		t.Fatalf("ruleset %v", rulesMap["ruleset_id"])
	}
	ids, _ := rulesMap["ids"].([]string)
	want := []string{"zeta", "alpha", "mid", "beta"}
	sort.Strings(want)
	if len(ids) != len(want) {
		t.Fatalf("ids %v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids %v want %v", ids, want)
		}
	}
	absent := InjectProofBag("## SCOPE BRIEF\nonly\n", "", FrozenRules{Rules: rules, RulesetID: "rules:abc123"})
	am := absent.Map()["rules"].(map[string]any)
	if am["present"] != false || am["chars"] != 0 {
		t.Fatalf("absent %+v", am)
	}
	if _, ok := am["text"]; ok {
		t.Fatal("absent text")
	}
	longBody := strings.Repeat("é", 450)
	longPrompt := "## Rules\n" + longBody + "\n## Next\nno\n"
	longSlice := SliceBlock(longPrompt, "rules")
	longBag := InjectProofBag(longPrompt, "tape", FrozenRules{
		Rules:     map[string]string{"only": "x"},
		RulesetID: "rules:long",
	})
	lm := longBag.Map()["rules"].(map[string]any)
	if _, ok := lm["text"]; ok {
		t.Fatal("long proof text")
	}
	if lm["chars"] != len([]byte(longSlice)) {
		t.Fatalf("chars %v want %d", lm["chars"], len([]byte(longSlice)))
	}
	prev, _ := lm["preview"].(string)
	if utf8.RuneCountInString(prev) != injectPreviewMax {
		t.Fatalf("preview runes %d", utf8.RuneCountInString(prev))
	}
	if prev != string([]rune(longSlice)[:injectPreviewMax]) {
		t.Fatal("preview bytes")
	}
}
