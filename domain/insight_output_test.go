// SPDX-License-Identifier: BUSL-1.1

package domain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func insightDoc() map[string]any {
	return map[string]any{
		"_format": insightOutputFormat,
		"id":      "pour-rows",
		"text": map[string]any{
			"type":        "string",
			"description": "Operator-facing answer.",
			"max_chars":   80,
		},
		"items": map[string]any{
			"type":        "array",
			"description": "Rows for the UI.",
			"min_items":   0,
			"max_items":   20,
			"items": map[string]any{
				"type":     "object",
				"required": []any{"name", "abv"},
				"fields": map[string]any{
					"name": map[string]any{"type": "string", "description": "Beer name."},
					"abv":  map[string]any{"type": "number", "description": "Alcohol by volume."},
					"note": map[string]any{"type": []any{"string", "null"}, "description": "Optional note."},
				},
			},
		},
		"rules": []any{"Use only tool evidence."},
	}
}

func beerCardDoc() map[string]any {
	return map[string]any{
		"_format": insightOutputFormat,
		"id":      "beer-card-v1",
		"title":   "Beer cards after Pour",
		"rules": []any{
			"Use only values present in the Zeus tool results already in this conversation.",
			"One object per beer you keep. Omit a beer that does not match the user's constraints.",
			"If the tool result is empty, return an empty items array and say so in text.",
			"Do not invent a brewery, a style, a price, or a rating.",
		},
		"text": map[string]any{
			"type":        "string",
			"description": "Short answer for the chat bubble. Name the count and the most useful fact. Leave the table to items.",
			"max_chars":   600,
		},
		"items": map[string]any{
			"type":        "array",
			"description": "Rows the beer list should render after processing.",
			"min_items":   0,
			"max_items":   12,
			"items": map[string]any{
				"type":                  "object",
				"additional_properties": false,
				"required":              []any{"name"},
				"fields": map[string]any{
					"name":  map[string]any{"type": "string", "description": "Beer name from the tool result."},
					"style": map[string]any{"type": []any{"string", "null"}, "description": "Style string from the tool result, or null if absent."},
					"abv":   map[string]any{"type": []any{"number", "null"}, "description": "ABV number from the tool result, or null if absent."},
					"why":   map[string]any{"type": "string", "description": "One short clause, grounded in fields on that same row, saying why it matches the question."},
				},
			},
		},
	}
}

func words(n int) string {
	parts := make([]string, n)
	for i := 0; i < n; i++ {
		parts[i] = "w" + strings.Repeat("x", 0) + itoaSmall(i)
	}
	return strings.Join(parts, " ")
}

func itoaSmall(n int) string {
	return strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(jsonNumber(n)), " ", ""), "+")
}

func jsonNumber(n int) string {
	return strings.TrimSpace(strings.ReplaceAll(
		func() string {
			b, _ := json.Marshal(n)
			return string(b)
		}(),
		" ",
		"",
	))
}

func TestBeerCardKeepsNameOnlyAndDropsMissingName(t *testing.T) {
	spec, err := ValidateInsightOutput(beerCardDoc(), "argument", "")
	if err != nil {
		t.Fatal(err)
	}
	block, warnings := RenderInsightOutputBlock(spec)
	if strings.Contains(block, "Beer cards after Pour") {
		t.Fatal("title must not render")
	}
	if !strings.HasPrefix(block, "## Insight output\n") {
		t.Fatalf("block %q", block)
	}
	if !strings.Contains(block, "- name (string, required): Beer name from the tool result.") {
		t.Fatalf("name line missing\n%s", block)
	}
	if !strings.Contains(block, "- style (string or null, optional):") {
		t.Fatal("style")
	}
	if !strings.Contains(block, "- abv (number or null, optional):") {
		t.Fatal("abv")
	}
	if !strings.Contains(block, "- why (string, optional):") {
		t.Fatal("why")
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings %v", warnings)
	}
	raw, _ := json.Marshal(map[string]any{
		"text": "One beer.",
		"items": []any{
			map[string]any{"name": "IPA"},
			map[string]any{"style": "stout"},
		},
	})
	parsed := ParseInsightOutput(string(raw), spec, "strip")
	if !parsed.OK || parsed.DroppedRows != 1 || len(parsed.Items) != 1 || parsed.Items[0]["name"] != "IPA" {
		t.Fatalf("%+v", parsed)
	}
	if _, ok := parsed.Items[0]["style"]; ok {
		t.Fatal("name-only row gained style")
	}
}

func TestTypeOnlyFieldNamesTheField(t *testing.T) {
	doc := insightDoc()
	items := doc["items"].(map[string]any)["items"].(map[string]any)
	fields := items["fields"].(map[string]any)
	fields["abv"] = map[string]any{"type": "number"}
	_, err := ValidateInsightOutput(doc, "settings", "")
	if err == nil || !strings.Contains(err.Error(), "abv") || !strings.Contains(err.Error(), "type-only") {
		t.Fatal(err)
	}
	de, ok := AsError(err)
	if !ok || de.Code != CodeCatalogParseFailed || de.Component != "catalog/config" || de.Retryable {
		t.Fatalf("%+v", err)
	}
	if !strings.HasPrefix(de.Message, "insight_output invalid: settings:") {
		t.Fatal(de.Message)
	}
}

func TestPerFieldRequiredPointsAtItemsRequired(t *testing.T) {
	doc := insightDoc()
	items := doc["items"].(map[string]any)["items"].(map[string]any)
	fields := items["fields"].(map[string]any)
	note := fields["note"].(map[string]any)
	note["required"] = false
	_, err := ValidateInsightOutput(doc, "", "")
	if err == nil || !strings.Contains(err.Error(), "items.required") {
		t.Fatal(err)
	}
}

func TestChatRequestKeysRejected(t *testing.T) {
	for _, key := range []string{"messages", "summary", "_hash", "output_request", "verbs", "contract"} {
		doc := insightDoc()
		doc[key] = []any{}
		_, err := ValidateInsightOutput(doc, "", "")
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s: %v", key, err)
		}
	}
}

func TestDescriptionOver80WordsTruncates(t *testing.T) {
	doc := insightDoc()
	doc["text"].(map[string]any)["description"] = words(90)
	spec, err := ValidateInsightOutput(doc, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(spec.TextDescription)) != 80 {
		t.Fatalf("words %d", len(strings.Fields(spec.TextDescription)))
	}
	if !hasWarningPrefix(spec.Warnings, "insight_output.text.description truncated hard") {
		t.Fatalf("%v", spec.Warnings)
	}
	soft := insightDoc()
	soft["text"].(map[string]any)["description"] = words(41)
	softSpec, err := ValidateInsightOutput(soft, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(softSpec.TextDescription)) != 41 {
		t.Fatal("soft should keep the words")
	}
	if !hasWarningContains(softSpec.Warnings, "soft budget") {
		t.Fatalf("%v", softSpec.Warnings)
	}
}

func TestRulesAndFieldDescriptionsHardCap(t *testing.T) {
	doc := insightDoc()
	long := words(90)
	doc["rules"] = []any{long}
	doc["items"].(map[string]any)["items"].(map[string]any)["fields"].(map[string]any)["name"].(map[string]any)["description"] = long
	spec, err := ValidateInsightOutput(doc, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.Fields(spec.Rules[0])) != 80 {
		t.Fatal("rule words")
	}
	var name InsightField
	for _, field := range spec.Fields {
		if field.Name == "name" {
			name = field
		}
	}
	if len(strings.Fields(name.Description)) != 80 {
		t.Fatal("field words")
	}
}

func TestMaxItemsWarnsAbove20AndRejectsAbove50(t *testing.T) {
	doc := insightDoc()
	doc["items"].(map[string]any)["max_items"] = 21
	spec, err := ValidateInsightOutput(doc, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if spec.MaxItems != 21 || !hasWarningContains(spec.Warnings, "max_items over soft budget") {
		t.Fatalf("%d %v", spec.MaxItems, spec.Warnings)
	}
	over := insightDoc()
	over["items"].(map[string]any)["max_items"] = 51
	if _, err := ValidateInsightOutput(over, "", ""); err == nil || !strings.Contains(err.Error(), "max_items") {
		t.Fatal(err)
	}
	omitted := insightDoc()
	delete(omitted["items"].(map[string]any), "max_items")
	spec, err = ValidateInsightOutput(omitted, "", "")
	if err != nil || spec.MaxItems != 20 {
		t.Fatalf("%v %d", err, spec.MaxItems)
	}
}

func TestRejectsObjectArrayAndSchemaKeywords(t *testing.T) {
	doc := insightDoc()
	fields := doc["items"].(map[string]any)["items"].(map[string]any)["fields"].(map[string]any)
	fields["abv"] = map[string]any{"type": "object", "description": "Nested."}
	if _, err := ValidateInsightOutput(doc, "", ""); err == nil || !strings.Contains(err.Error(), "abv") {
		t.Fatal(err)
	}
	doc = insightDoc()
	fields = doc["items"].(map[string]any)["items"].(map[string]any)["fields"].(map[string]any)
	fields["name"] = map[string]any{"type": "string", "description": "Beer name.", "$ref": "#/x"}
	if _, err := ValidateInsightOutput(doc, "", ""); err == nil || !strings.Contains(err.Error(), "$ref") {
		t.Fatal(err)
	}
	doc = insightDoc()
	fields = doc["items"].(map[string]any)["items"].(map[string]any)["fields"].(map[string]any)
	fields["name"] = map[string]any{"type": "string", "description": "Beer name.", "formats": "date-time"}
	if _, err := ValidateInsightOutput(doc, "", ""); err == nil || !strings.Contains(err.Error(), "formats") {
		t.Fatal(err)
	}
}

func TestParseFenceEmptyItemsAndNoTextCoercion(t *testing.T) {
	spec, err := ValidateInsightOutput(insightDoc(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw := "```json\n" + `{"text":"Pour the IPA.","items":[]}` + "\n```"
	parsed := ParseInsightOutput(raw, spec, "")
	if !parsed.OK || parsed.Text != "Pour the IPA." || len(parsed.Items) != 0 {
		t.Fatalf("%+v", parsed)
	}
	coerced := ParseInsightOutput(`{"text":12,"items":[]}`, spec, "strip")
	if coerced.OK || len(coerced.Items) != 0 {
		t.Fatalf("%+v", coerced)
	}
}

func TestParseDropsAbvStringAndKeepsValidRow(t *testing.T) {
	spec, err := ValidateInsightOutput(insightDoc(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"text": "Two rows.",
		"items": []any{
			map[string]any{"name": "IPA", "abv": "high"},
			map[string]any{"name": "Stout", "abv": 5},
		},
	})
	parsed := ParseInsightOutput(string(raw), spec, "strip")
	if !parsed.OK || parsed.DroppedRows != 1 || len(parsed.Items) != 1 {
		t.Fatalf("%+v", parsed)
	}
	if parsed.Items[0]["name"] != "Stout" || parsed.Items[0]["abv"] != 5 {
		t.Fatalf("%#v", parsed.Items[0])
	}
	if !hasWarningContains(parsed.Warnings, "insight_output.row_dropped") {
		t.Fatal(parsed.Warnings)
	}
}

func TestParseDropsExtraProperty(t *testing.T) {
	spec, err := ValidateInsightOutput(insightDoc(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"text":  strings.Repeat("a", 100),
		"items": []any{map[string]any{"name": "IPA", "abv": 6, "extra": 1}},
	})
	parsed := ParseInsightOutput(string(raw), spec, "strip")
	if !parsed.OK || len(parsed.Items) != 1 {
		t.Fatalf("%+v", parsed)
	}
	if _, ok := parsed.Items[0]["extra"]; ok {
		t.Fatal("extra kept")
	}
	if parsed.Items[0]["name"] != "IPA" || parsed.Items[0]["abv"] != 6 {
		t.Fatalf("%#v", parsed.Items[0])
	}
	if !strings.HasSuffix(parsed.Text, "…") || len([]rune(parsed.Text)) != 80 {
		t.Fatalf("text %q", parsed.Text)
	}
	if !hasWarningContains(parsed.Warnings, "insight_output.additional_properties:extra") {
		t.Fatal(parsed.Warnings)
	}
}

func TestParseMaxItemsKeepsFirstTwoOfFive(t *testing.T) {
	doc := insightDoc()
	doc["items"].(map[string]any)["max_items"] = 2
	spec, err := ValidateInsightOutput(doc, "", "")
	if err != nil {
		t.Fatal(err)
	}
	items := make([]any, 5)
	for i := 0; i < 5; i++ {
		items[i] = map[string]any{"name": "b" + jsonNumber(i), "abv": i}
	}
	raw, _ := json.Marshal(map[string]any{"text": "Five.", "items": items})
	parsed := ParseInsightOutput(string(raw), spec, "strip")
	if !parsed.OK || len(parsed.Items) != 2 {
		t.Fatalf("%+v", parsed)
	}
	if parsed.Items[0]["name"] != "b0" || parsed.Items[1]["name"] != "b1" {
		t.Fatalf("%#v", parsed.Items)
	}
	if !hasWarningContains(parsed.Warnings, "insight_output.items_truncated") {
		t.Fatal(parsed.Warnings)
	}
}

func TestEmptyRequiredStringDropsRowOptionalEmptyKept(t *testing.T) {
	spec, err := ValidateInsightOutput(insightDoc(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"text": "One.",
		"items": []any{
			map[string]any{"name": "  ", "abv": 5},
			map[string]any{"name": "Stout", "abv": 5, "note": "  "},
		},
	})
	parsed := ParseInsightOutput(string(raw), spec, "strip")
	if !parsed.OK || len(parsed.Items) != 1 || parsed.DroppedRows != 1 {
		t.Fatalf("%+v", parsed)
	}
	if parsed.Items[0]["name"] != "Stout" || parsed.Items[0]["note"] != "" {
		t.Fatalf("%#v", parsed.Items[0])
	}
}

func TestLoadFileSetsSourceAndRejectsOver16KB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "insight_output_analytics.json")
	raw, _ := json.Marshal(insightDoc())
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := LoadInsightOutputFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Source != "file" || spec.Path != path || spec.ID != "pour-rows" {
		t.Fatalf("%+v", spec)
	}
	var note InsightField
	for _, field := range spec.Fields {
		if field.Name == "note" {
			note = field
		}
	}
	if note.RenderType() != "string or null" || note.Required {
		t.Fatalf("%+v", note)
	}
	big := filepath.Join(dir, "insight_output.json")
	if err := os.WriteFile(big, append([]byte("{"), bytesRepeat(17000)...), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = LoadInsightOutputFile(big)
	if err == nil || !strings.Contains(err.Error(), "16 KB") {
		t.Fatal(err)
	}
}

func TestLayerAObjectIsNotInsightParse(t *testing.T) {
	spec, err := ValidateInsightOutput(insightDoc(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"summary":             "Found beers",
		"confidence":          "high",
		"policy_action":       "answer",
		"wish_i_knew":         "hidden",
		"query_decomposition": map[string]any{"intent": "List"},
		"decomposition":       map[string]any{"targets": []any{}},
	})
	parsed := ParseInsightOutput(string(raw), spec, "strip")
	if parsed.OK || parsed.Text != "" || len(parsed.Items) != 0 {
		t.Fatalf("%+v", parsed)
	}
}

func hasWarningPrefix(warnings []string, prefix string) bool {
	for _, warning := range warnings {
		if strings.HasPrefix(warning, prefix) {
			return true
		}
	}
	return false
}

func hasWarningContains(warnings []string, part string) bool {
	for _, warning := range warnings {
		if strings.Contains(warning, part) {
			return true
		}
	}
	return false
}

func bytesRepeat(n int) []byte {
	return []byte(strings.Repeat("x", n))
}
