// SPDX-License-Identifier: BUSL-1.1

package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var insightFenceRE = regexp.MustCompile("(?is)^\\s*```(?:json)?\\s*\\n?(.*?)\\n?```\\s*$")

// ParseInsightOutput parses one model payload. Text is not coerced.
// onError "strip" (default) drops a bad field or, when it is required, the row.
// Parse failure clears items and sets OK false; it does not fail the turn.
func ParseInsightOutput(raw string, spec InsightOutput, onError string) InsightParse {
	if onError == "" {
		onError = "strip"
	}
	var warnings []string
	var errs []string
	stripped := stripOneInsightFence(raw)
	obj, rawKeys, jsonError := loadsInsightObject(stripped)
	if jsonError != "" {
		return InsightParse{Errors: []string{jsonError}}
	}
	var extra []string
	for key := range obj {
		if key != "text" && key != "items" {
			extra = append(extra, key)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		warnings = append(warnings, "insight_output.extra_keys:"+strings.Join(extra, ","))
	}
	textVal, textOK := obj["text"].(string)
	itemsVal, itemsOK := asArray(obj["items"])
	if !textOK {
		errs = append(errs, "insight_output text must be a string")
	}
	if !itemsOK {
		errs = append(errs, "insight_output items must be an array")
	}
	if !textOK || !itemsOK {
		return InsightParse{Warnings: warnings, Errors: errs, RawKeys: rawKeys}
	}
	text := textVal
	if utf8.RuneCountInString(text) > spec.TextMaxChars {
		limit := spec.TextMaxChars
		if limit < 1 {
			limit = 1
		}
		text = string([]rune(text)[:limit-1]) + "…"
		warnings = append(warnings, "insight_output.text_truncated")
	}
	rowsIn := itemsVal
	if len(rowsIn) > spec.MaxItems {
		rowsIn = rowsIn[:spec.MaxItems]
		warnings = append(warnings, "insight_output.items_truncated")
	}
	known := map[string]InsightField{}
	for _, field := range spec.Fields {
		known[field.Name] = field
	}
	var kept []map[string]any
	dropped := 0
	failed := false
	var extraNames []string
	seenExtra := map[string]struct{}{}
	for _, row := range rowsIn {
		obj, ok := row.(map[string]any)
		if !ok {
			dropped++
			if onError == "fail" {
				failed = true
				errs = append(errs, "insight_output row must be an object")
			}
			continue
		}
		built, rowDropped, rowFailed, rowErrs := convertInsightRow(obj, known, spec.AdditionalProperties, onError, &extraNames, seenExtra)
		errs = append(errs, rowErrs...)
		if rowFailed {
			failed = true
		}
		if rowDropped || built == nil {
			dropped++
			continue
		}
		kept = append(kept, built)
	}
	if dropped > 0 {
		warnings = append(warnings, "insight_output.row_dropped")
	}
	if len(extraNames) > 0 && !spec.AdditionalProperties {
		sort.Strings(extraNames)
		warnings = append(warnings, "insight_output.additional_properties:"+strings.Join(extraNames, ","))
	}
	ok := !failed
	if len(kept) < spec.MinItems {
		ok = false
		errs = append(errs, fmt.Sprintf("insight_output min_items %d not met (%d)", spec.MinItems, len(kept)))
	}
	if !ok {
		kept = nil
	}
	return InsightParse{
		OK:          ok,
		Text:        text,
		Items:       kept,
		Warnings:    warnings,
		Errors:      errs,
		RawKeys:     rawKeys,
		DroppedRows: dropped,
	}
}

func stripOneInsightFence(text string) string {
	stripped := strings.TrimSpace(text)
	m := insightFenceRE.FindStringSubmatch(stripped)
	if m == nil {
		return stripped
	}
	return strings.TrimSpace(m[1])
}

func loadsInsightObject(text string) (map[string]any, []string, string) {
	loaded, err := decodeInsightJSON(text)
	if err == nil {
		if obj, ok := loaded.(map[string]any); ok {
			return obj, insightMapKeys(obj), ""
		}
	}
	scanned := firstBalancedObject(text)
	if scanned == "" {
		if err == nil && loaded != nil {
			return nil, nil, "insight_output JSON must be an object"
		}
		return nil, nil, "insight_output JSON parse failed"
	}
	loaded, err = decodeInsightJSON(scanned)
	if err != nil {
		return nil, nil, "insight_output JSON parse failed"
	}
	obj, ok := loaded.(map[string]any)
	if !ok {
		return nil, nil, "insight_output JSON must be an object"
	}
	return obj, insightMapKeys(obj), ""
}

func decodeInsightJSON(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var loaded any
	if err := dec.Decode(&loaded); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("trailing JSON")
		}
		return nil, err
	}
	return loaded, nil
}

func firstBalancedObject(text string) string {
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return ""
	}
	depth := 0
	inString := false
	escape := false
	for i := start; i < len(text); i++ {
		c := text[i]
		if inString {
			if escape {
				escape = false
				continue
			}
			if c == '\\' {
				escape = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[start : i+1]
			}
		}
	}
	return ""
}

func convertInsightRow(row map[string]any, known map[string]InsightField, additional bool, onError string, extraNames *[]string, seenExtra map[string]struct{}) (map[string]any, bool, bool, []string) {
	built := map[string]any{}
	var errs []string
	failed := false
	for key, value := range row {
		field, ok := known[key]
		if !ok {
			if additional {
				built[key] = normalizeInsightValue(value)
			} else if _, seen := seenExtra[key]; !seen {
				seenExtra[key] = struct{}{}
				*extraNames = append(*extraNames, key)
			}
			continue
		}
		action, converted := convertInsightValue(field, value, onError)
		switch action {
		case "keep":
			built[field.Name] = converted
		case "omit":
			continue
		case "fail":
			errs = append(errs, fmt.Sprintf("insight_output field '%s' type mismatch", field.Name))
			return nil, true, true, errs
		default:
			return nil, true, failed, errs
		}
	}
	for _, field := range known {
		if field.Required && !insightMapHas(row, field.Name) {
			return nil, true, failed, errs
		}
		if insightMapHas(row, field.Name) && !insightMapHas(built, field.Name) && field.Required {
			return nil, true, failed, errs
		}
	}
	return built, false, failed, errs
}

func convertInsightValue(field InsightField, value any, onError string) (string, any) {
	if value == nil {
		if field.Nullable {
			return "keep", nil
		}
		return badInsightValue(field, onError), nil
	}
	switch field.TypeName {
	case "string":
		text, ok := value.(string)
		if !ok {
			return badInsightValue(field, onError), nil
		}
		text = strings.TrimSpace(text)
		if field.Required && text == "" {
			return badInsightValue(field, onError), nil
		}
		if utf8.RuneCountInString(text) > field.MaxChars {
			text = string([]rune(text)[:field.MaxChars])
		}
		if len(field.Enum) > 0 && !insightEnumHas(field.Enum, text) {
			return badInsightValue(field, onError), nil
		}
		return "keep", text
	case "boolean":
		b, ok := value.(bool)
		if !ok {
			return badInsightValue(field, onError), nil
		}
		return "keep", b
	case "integer":
		n, ok := insightInteger(value)
		if !ok {
			return badInsightValue(field, onError), nil
		}
		return "keep", n
	case "number":
		n, ok := insightNumber(value)
		if !ok {
			return badInsightValue(field, onError), nil
		}
		return "keep", n
	default:
		return badInsightValue(field, onError), nil
	}
}

func badInsightValue(field InsightField, onError string) string {
	if onError == "fail" {
		return "fail"
	}
	if field.Required {
		return "drop_row"
	}
	return "omit"
}

func insightInteger(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		if v < math.MinInt || v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return 0, false
		}
		i, err := v.Int64()
		if err != nil || i < math.MinInt || i > math.MaxInt {
			return 0, false
		}
		return int(i), true
	default:
		return 0, false
	}
}

func insightNumber(value any) (any, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		if v < math.MinInt || v > math.MaxInt {
			return nil, false
		}
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		return v, true
	case json.Number:
		if !strings.ContainsAny(v.String(), ".eE") {
			if i, err := v.Int64(); err == nil && i >= math.MinInt && i <= math.MaxInt {
				return int(i), true
			}
		}
		f, err := v.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return f, true
	default:
		return nil, false
	}
}

func normalizeInsightValue(value any) any {
	if n, ok := insightNumber(value); ok {
		switch value.(type) {
		case json.Number, float64, int, int64:
			return n
		}
	}
	return value
}

func insightMapHas(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func insightEnumHas(enum []string, text string) bool {
	for _, item := range enum {
		if item == text {
			return true
		}
	}
	return false
}
