// SPDX-License-Identifier: BUSL-1.1

package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	insightOutputFormat  = "zeus.insight_output.v1"
	insightOutputHeading = "## Insight output"

	insightTextSoftWords   = 40
	insightTextHardWords   = 80
	insightTextMaxDefault  = 800
	insightTextMaxMin      = 80
	insightTextMaxMax      = 2000
	insightFieldMaxDefault = 240
	insightFieldMaxMax     = 500
	insightMaxItemsDefault = 20
	insightMaxItemsSoft    = 20
	insightMaxItemsHard    = 50
	insightFieldsSoft      = 8
	insightFieldsHard      = 12
	insightRulesMax        = 8
	insightEnumMax         = 8
	insightEnumValueMax    = 32
	insightFileSoftBytes   = 8 * 1024
	insightFileHardBytes   = 16 * 1024
	insightRenderTarget    = 1200
	insightRenderHard      = 2500

	insightComponent = "catalog/config"
)

var (
	insightChatKeys = []string{
		"messages", "verbs", "_hash", "contract", "instructions",
		"guidance", "output_request", "app_output", "summary",
	}
	insightAllowedTop = map[string]struct{}{
		"_format": {}, "id": {}, "title": {}, "text": {}, "items": {}, "rules": {},
	}
	insightScalarTypes = map[string]struct{}{
		"string": {}, "number": {}, "integer": {}, "boolean": {},
	}
	insightBannedFieldKeys = []string{"format", "formats", "$ref", "allOf", "oneOf", "anyOf"}
	insightReservedFields  = map[string]struct{}{
		"summary": {}, "confidence": {}, "query_decomposition": {}, "decomposition": {},
		"policy_action": {}, "business_rules_triggers": {}, "app_output": {},
		"wish_i_knew": {}, "jail_break_attempt": {}, "subject_confidence": {},
		"hooks_jailbreak_score": {}, "text": {}, "items": {},
	}
	insightFieldNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	insightIDRE        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	insightFenceRE     = regexp.MustCompile("(?is)^\\s*```(?:json)?\\s*\\n?(.*?)\\n?```\\s*$")
)

// InsightField is one items-row field. Unions render as "string or null".
type InsightField struct {
	Name        string
	TypeName    string
	Nullable    bool
	Description string
	Required    bool
	MaxChars    int
	Enum        []string
}

// RenderType is the prompt type label.
func (f InsightField) RenderType() string {
	if f.Nullable {
		return f.TypeName + " or null"
	}
	return f.TypeName
}

// InsightOutput is a validated zeus.insight_output.v1 document.
// Warnings are soft caps, not failures. Title is accepted and not stored.
type InsightOutput struct {
	ID                   string
	TextDescription      string
	TextMaxChars         int
	ItemsDescription     string
	MinItems             int
	MaxItems             int
	AdditionalProperties bool
	Fields               []InsightField
	Rules                []string
	Warnings             []string
	Source               string
	Path                 string
}

// InsightParse is one model payload after a single fence strip.
// Warnings do not clear OK.
type InsightParse struct {
	OK          bool
	Text        string
	Items       []map[string]any
	Warnings    []string
	Errors      []string
	RawKeys     []string
	DroppedRows int
}

// ValidateInsightOutput rejects a bad schema. Type-only fields name the field.
// Soft caps warn and, for descriptions, truncate at 80 words.
func ValidateInsightOutput(document any, source, path string) (InsightOutput, error) {
	spec, err := validateInsightDocument(document, -1, source, path)
	if err != nil {
		return InsightOutput{}, insightInvalid(insightLabel(source, path), err)
	}
	return spec, nil
}

// LoadInsightOutputFile reads one file. The caller does not try the next path.
func LoadInsightOutputFile(path string) (InsightOutput, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return InsightOutput{}, insightInvalid(path, err)
	}
	if len(data) > insightFileHardBytes {
		return InsightOutput{}, insightInvalid(path, fmt.Errorf("insight_output file size %d exceeds 16 KB", len(data)))
	}
	if !utf8.Valid(data) {
		return InsightOutput{}, insightInvalid(path, errors.New("insight_output is not utf-8"))
	}
	var document any
	if err := json.Unmarshal(data, &document); err != nil {
		return InsightOutput{}, insightInvalid(path, err)
	}
	spec, err := validateInsightDocument(document, len(data), "file", path)
	if err != nil {
		return InsightOutput{}, insightInvalid(path, err)
	}
	return spec, nil
}

// RenderInsightOutputBlock is one markdown block. No raw file and no sample facts.
// Above 1200 characters warns. Above 2500, field descriptions shorten from the end.
func RenderInsightOutputBlock(spec InsightOutput) (string, []string) {
	var warnings []string
	descriptions := make([]string, len(spec.Fields))
	for i, field := range spec.Fields {
		descriptions[i] = field.Description
	}
	text := buildInsightBlock(spec, descriptions)
	if utf8.RuneCountInString(text) > insightRenderTarget {
		warnings = append(warnings, fmt.Sprintf("insight_output.render over target (%d > %d chars)", utf8.RuneCountInString(text), insightRenderTarget))
	}
	if utf8.RuneCountInString(text) > insightRenderHard {
		for utf8.RuneCountInString(text) > insightRenderHard {
			idx := -1
			for i := len(descriptions) - 1; i >= 0; i-- {
				if descriptions[i] != "" {
					idx = i
					break
				}
			}
			if idx < 0 {
				break
			}
			descriptions[idx] = shortenInsightDesc(descriptions[idx])
			text = buildInsightBlock(spec, descriptions)
		}
		if utf8.RuneCountInString(text) > insightRenderHard {
			text = string([]rune(text)[:insightRenderHard])
		}
		warnings = append(warnings, "insight_output.render truncated to 2500")
	}
	return text, warnings
}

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

func insightLabel(source, path string) string {
	if path != "" {
		return path
	}
	return source
}

func insightInvalid(label string, err error) *Error {
	msg := err.Error()
	return NewCatalog(CodeCatalogParseFailed, insightComponent,
		WithMessage("insight_output invalid: "+label+": "+msg),
		WithRetryable(false),
		WithCause(err),
	)
}

func validateInsightDocument(document any, sizeBytes int, source, path string) (InsightOutput, error) {
	doc, ok := document.(map[string]any)
	if !ok || doc == nil {
		return InsightOutput{}, errors.New("insight_output must be a dict")
	}
	for _, key := range insightChatKeys {
		if _, found := doc[key]; found {
			return InsightOutput{}, fmt.Errorf("insight_output rejects chat-request key '%s'", key)
		}
	}
	for key := range doc {
		if _, allowed := insightAllowedTop[key]; !allowed {
			return InsightOutput{}, fmt.Errorf("insight_output rejects unknown key '%s'", key)
		}
	}
	if asString(doc["_format"]) != insightOutputFormat {
		return InsightOutput{}, fmt.Errorf("insight_output _format must be exactly '%s'", insightOutputFormat)
	}
	size := sizeBytes
	if size < 0 {
		n, err := insightJSONSize(doc)
		if err != nil {
			return InsightOutput{}, err
		}
		size = n
	}
	if size > insightFileHardBytes {
		return InsightOutput{}, fmt.Errorf("insight_output file size %d exceeds 16 KB", size)
	}
	var warnings []string
	if size > insightFileSoftBytes {
		warnings = append(warnings, fmt.Sprintf("insight_output file size %d exceeds 8 KB", size))
	}
	if err := acceptInsightTitle(doc["title"]); err != nil {
		return InsightOutput{}, err
	}
	specID, err := optionalInsightID(doc["id"])
	if err != nil {
		return InsightOutput{}, err
	}
	rules, ruleWarns, err := parseInsightRules(doc["rules"])
	if err != nil {
		return InsightOutput{}, err
	}
	warnings = append(warnings, ruleWarns...)
	textDesc, textMax, textWarns, err := parseInsightTextSchema(doc["text"])
	if err != nil {
		return InsightOutput{}, err
	}
	warnings = append(warnings, textWarns...)
	itemsDesc, minItems, maxItems, additional, fields, itemWarns, err := parseInsightItemsSchema(doc["items"])
	if err != nil {
		return InsightOutput{}, err
	}
	warnings = append(warnings, itemWarns...)
	return InsightOutput{
		ID:                   specID,
		TextDescription:      textDesc,
		TextMaxChars:         textMax,
		ItemsDescription:     itemsDesc,
		MinItems:             minItems,
		MaxItems:             maxItems,
		AdditionalProperties: additional,
		Fields:               fields,
		Rules:                rules,
		Warnings:             warnings,
		Source:               source,
		Path:                 path,
	}, nil
}

func insightJSONSize(document map[string]any) (int, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(document); err != nil {
		return 0, fmt.Errorf("insight_output is not JSON-serializable: %s", err.Error())
	}
	n := bytes.TrimRight(buf.Bytes(), "\n")
	return len(n), nil
}

func acceptInsightTitle(raw any) error {
	if raw == nil {
		return nil
	}
	if _, ok := raw.(string); !ok {
		return errors.New("insight_output title must be a string")
	}
	return nil
}

func optionalInsightID(raw any) (string, error) {
	if raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok || !insightIDRE.MatchString(s) {
		return "", errors.New("insight_output id must match [a-z0-9][a-z0-9-]{0,63}")
	}
	return s, nil
}

func parseInsightRules(raw any) ([]string, []string, error) {
	if raw == nil {
		return nil, nil, nil
	}
	n, isList := insightListLen(raw)
	if !isList {
		return nil, nil, errors.New("insight_output rules must be a list of strings")
	}
	if n > insightRulesMax {
		return nil, nil, fmt.Errorf("insight_output rules must be 0-%d strings", insightRulesMax)
	}
	items, ok := stringList(raw)
	if !ok {
		return nil, nil, errors.New("insight_output rules must be non-empty strings")
	}
	var rules []string
	var warnings []string
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return nil, nil, errors.New("insight_output rules must be non-empty strings")
		}
		text, warns := truncateInsightWords(strings.TrimSpace(item), insightTextSoftWords, insightTextHardWords, "insight_output.rules")
		warnings = append(warnings, warns...)
		rules = append(rules, text)
	}
	return rules, warnings, nil
}

func parseInsightTextSchema(raw any) (string, int, []string, error) {
	doc, ok := raw.(map[string]any)
	if !ok || doc == nil {
		return "", 0, nil, errors.New("insight_output text must be a dict")
	}
	if asString(doc["type"]) != "string" {
		return "", 0, nil, errors.New("insight_output text.type must be string")
	}
	description, ok := doc["description"].(string)
	if !ok || strings.TrimSpace(description) == "" {
		return "", 0, nil, errors.New("insight_output text requires non-empty description (type-only is not enough)")
	}
	maxChars, err := requireInsightInt(doc["max_chars"], "text.max_chars", insightTextMaxDefault, insightTextMaxMin, insightTextMaxMax)
	if err != nil {
		return "", 0, nil, err
	}
	text, warnings := truncateInsightWords(strings.TrimSpace(description), insightTextSoftWords, insightTextHardWords, "insight_output.text.description")
	return text, maxChars, warnings, nil
}

func parseInsightItemsSchema(raw any) (string, int, int, bool, []InsightField, []string, error) {
	doc, ok := raw.(map[string]any)
	if !ok || doc == nil {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items must be a dict")
	}
	if asString(doc["type"]) != "array" {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items.type must be array")
	}
	description, ok := doc["description"].(string)
	if !ok || strings.TrimSpace(description) == "" {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items requires non-empty description (type-only is not enough)")
	}
	var warnings []string
	description, descWarns := truncateInsightWords(strings.TrimSpace(description), insightTextSoftWords, insightTextHardWords, "insight_output.items.description")
	warnings = append(warnings, descWarns...)
	minItems, err := requireInsightInt(doc["min_items"], "items.min_items", 0, 0, insightMaxItemsHard)
	if err != nil {
		return "", 0, 0, false, nil, nil, err
	}
	maxItems, err := requireInsightInt(doc["max_items"], "items.max_items", insightMaxItemsDefault, 0, insightMaxItemsHard)
	if err != nil {
		return "", 0, 0, false, nil, nil, err
	}
	if minItems > maxItems {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items.min_items must be <= items.max_items")
	}
	if maxItems > insightMaxItemsSoft {
		warnings = append(warnings, fmt.Sprintf("insight_output.max_items over soft budget (%d > %d)", maxItems, insightMaxItemsSoft))
	}
	inner, ok := doc["items"].(map[string]any)
	if !ok || inner == nil {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items.items must be a dict")
	}
	if asString(inner["type"]) != "object" {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items.items.type must be object")
	}
	fieldsRaw, ok := inner["fields"].(map[string]any)
	if !ok || fieldsRaw == nil {
		return "", 0, 0, false, nil, nil, errors.New("insight_output items.items.fields must be a dict")
	}
	if len(fieldsRaw) == 0 || len(fieldsRaw) > insightFieldsHard {
		return "", 0, 0, false, nil, nil, fmt.Errorf("insight_output items require 1-%d fields, got %d", insightFieldsHard, len(fieldsRaw))
	}
	if len(fieldsRaw) > insightFieldsSoft {
		warnings = append(warnings, fmt.Sprintf("insight_output.fields over soft budget (%d > %d)", len(fieldsRaw), insightFieldsSoft))
	}
	additionalRaw, hasAdditional := inner["additional_properties"]
	if !hasAdditional {
		additionalRaw, hasAdditional = doc["additional_properties"]
	}
	additional := false
	if hasAdditional && additionalRaw != nil {
		b, ok := additionalRaw.(bool)
		if !ok {
			return "", 0, 0, false, nil, nil, errors.New("insight_output additional_properties must be a boolean")
		}
		additional = b
	}
	names := insightMapKeys(fieldsRaw)
	sort.Strings(names)
	required, err := insightRequiredNames(inner["required"], names)
	if err != nil {
		return "", 0, 0, false, nil, nil, err
	}
	fields := make([]InsightField, 0, len(names))
	for _, name := range names {
		field, fieldWarns, err := parseInsightField(name, fieldsRaw[name], required[name])
		if err != nil {
			return "", 0, 0, false, nil, nil, err
		}
		warnings = append(warnings, fieldWarns...)
		fields = append(fields, field)
	}
	return description, minItems, maxItems, additional, fields, warnings, nil
}

func insightRequiredNames(raw any, fieldNames []string) (map[string]bool, error) {
	out := map[string]bool{}
	if raw == nil {
		return out, nil
	}
	names, ok := stringList(raw)
	if !ok {
		return nil, errors.New("insight_output items.required must be a list of field names")
	}
	known := map[string]struct{}{}
	for _, name := range fieldNames {
		known[name] = struct{}{}
	}
	for _, name := range names {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("insight_output items.required names unknown field '%s'", name)
		}
		out[name] = true
	}
	return out, nil
}

func parseInsightField(name string, spec any, required bool) (InsightField, []string, error) {
	if !insightFieldNameRE.MatchString(name) {
		return InsightField{}, nil, fmt.Errorf("insight_output field name '%s' is invalid", name)
	}
	if _, reserved := insightReservedFields[name]; reserved {
		return InsightField{}, nil, fmt.Errorf("insight_output field name '%s' is reserved", name)
	}
	doc, ok := spec.(map[string]any)
	if !ok || doc == nil {
		return InsightField{}, nil, fmt.Errorf("insight_output field '%s' must be {type, description} object", name)
	}
	if _, found := doc["required"]; found {
		return InsightField{}, nil, fmt.Errorf("insight_output field '%s' required is not a field flag; list the name in items.required", name)
	}
	for _, banned := range insightBannedFieldKeys {
		if _, found := doc[banned]; found {
			return InsightField{}, nil, fmt.Errorf("insight_output field '%s' rejects %s", name, banned)
		}
	}
	if _, found := doc["type"]; !found {
		return InsightField{}, nil, fmt.Errorf("insight_output field '%s' missing type", name)
	}
	description, ok := doc["description"].(string)
	if !ok || strings.TrimSpace(description) == "" {
		return InsightField{}, nil, fmt.Errorf("insight_output field '%s' requires non-empty description (type-only is not enough)", name)
	}
	description, warnings := truncateInsightWords(strings.TrimSpace(description), insightTextSoftWords, insightTextHardWords, "insight_output.field."+name+".description")
	typeName, nullable, err := parseInsightType(doc["type"], name)
	if err != nil {
		return InsightField{}, nil, err
	}
	maxChars := insightFieldMaxDefault
	if _, found := doc["max_chars"]; found {
		maxChars, err = requireInsightInt(doc["max_chars"], fmt.Sprintf("field '%s' max_chars", name), insightFieldMaxDefault, 1, insightFieldMaxMax)
		if err != nil {
			return InsightField{}, nil, err
		}
	}
	var enum []string
	if _, found := doc["enum"]; found {
		enum, err = parseInsightEnum(doc["enum"], name)
		if err != nil {
			return InsightField{}, nil, err
		}
	}
	if len(enum) > 0 && typeName != "string" {
		return InsightField{}, nil, fmt.Errorf("insight_output field '%s' enum is only allowed on string", name)
	}
	return InsightField{
		Name:        name,
		TypeName:    typeName,
		Nullable:    nullable,
		Description: description,
		Required:    required,
		MaxChars:    maxChars,
		Enum:        enum,
	}, warnings, nil
}

func parseInsightType(raw any, name string) (string, bool, error) {
	if s, ok := raw.(string); ok {
		if s == "object" || s == "array" {
			return "", false, fmt.Errorf("insight_output field '%s' rejects type %s", name, s)
		}
		if _, allowed := insightScalarTypes[s]; !allowed {
			return "", false, fmt.Errorf("insight_output field '%s' type '%s' is not allowed", name, s)
		}
		return s, false, nil
	}
	items, ok := stringList(raw)
	if !ok {
		return "", false, fmt.Errorf("insight_output field '%s' type is invalid", name)
	}
	if len(items) != 2 {
		return "", false, fmt.Errorf("insight_output field '%s' type union must be two members including null", name)
	}
	hasNull := false
	other := ""
	for _, item := range items {
		if item == "null" {
			hasNull = true
			continue
		}
		if other != "" {
			return "", false, fmt.Errorf("insight_output field '%s' type union must be a scalar or null", name)
		}
		other = item
	}
	if !hasNull {
		return "", false, fmt.Errorf("insight_output field '%s' type union must include null", name)
	}
	if _, allowed := insightScalarTypes[other]; !allowed || other == "" {
		return "", false, fmt.Errorf("insight_output field '%s' type union must be a scalar or null", name)
	}
	return other, true, nil
}

func parseInsightEnum(raw any, name string) ([]string, error) {
	items, ok := stringList(raw)
	if !ok || len(items) < 1 || len(items) > insightEnumMax {
		return nil, fmt.Errorf("insight_output field '%s' enum must be 1-%d strings", name, insightEnumMax)
	}
	for _, item := range items {
		if utf8.RuneCountInString(item) > insightEnumValueMax {
			return nil, fmt.Errorf("insight_output field '%s' enum values must be strings of at most %d characters", name, insightEnumValueMax)
		}
	}
	return items, nil
}

func requireInsightInt(value any, label string, def, low, high int) (int, error) {
	if value == nil {
		return def, nil
	}
	n, ok := wholeInsightInt(value)
	if !ok {
		return 0, fmt.Errorf("insight_output %s must be an integer", label)
	}
	if n < low || n > high {
		return 0, fmt.Errorf("insight_output %s must be %d-%d", label, low, high)
	}
	return n, nil
}

func wholeInsightInt(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		if v < math.MinInt || v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		if v < math.MinInt || v > math.MaxInt {
			return 0, false
		}
		return int(v), true
	case json.Number:
		i, err := v.Int64()
		if err != nil || strings.ContainsAny(v.String(), ".eE") {
			return 0, false
		}
		if i < math.MinInt || i > math.MaxInt {
			return 0, false
		}
		return int(i), true
	default:
		return 0, false
	}
}

func truncateInsightWords(text string, soft, hard int, label string) (string, []string) {
	words := strings.Fields(text)
	if len(words) > hard {
		return strings.Join(words[:hard], " "), []string{fmt.Sprintf("%s truncated hard %d → %d words", label, len(words), hard)}
	}
	if len(words) > soft {
		return text, []string{fmt.Sprintf("%s over soft budget (%d > %d words)", label, len(words), soft)}
	}
	return text, nil
}

func buildInsightBlock(spec InsightOutput, descriptions []string) string {
	lines := []string{
		insightOutputHeading,
		"",
		fmt.Sprintf("text (string, max_chars=%d): %s", spec.TextMaxChars, spec.TextDescription),
		"",
		fmt.Sprintf("items (array, max_items=%d): %s", spec.MaxItems, spec.ItemsDescription),
		"",
	}
	for i, field := range spec.Fields {
		desc := ""
		if i < len(descriptions) {
			desc = descriptions[i]
		}
		flag := "optional"
		if field.Required {
			flag = "required"
		}
		lines = append(lines, fmt.Sprintf("- %s (%s, %s): %s", field.Name, field.RenderType(), flag, desc))
	}
	if len(spec.Rules) > 0 {
		lines = append(lines, "", "Rules for this reply:")
		for _, rule := range spec.Rules {
			lines = append(lines, "- "+rule)
		}
	}
	lines = append(lines, "", insightShapeExample(spec.Fields))
	return strings.Join(lines, "\n")
}

func insightShapeExample(fields []InsightField) string {
	row := map[string]any{}
	for _, field := range fields {
		if field.Nullable {
			row[field.Name] = nil
		} else {
			row[field.Name] = "..."
		}
	}
	raw, err := json.Marshal(map[string]any{"text": "...", "items": []any{row}})
	if err != nil {
		return `{"text":"...","items":[]}`
	}
	return string(raw)
}

func shortenInsightDesc(current string) string {
	r := []rune(current)
	cut := len(r) / 4
	if cut < 16 {
		cut = 16
	}
	if cut >= len(r) {
		return ""
	}
	return strings.TrimRight(string(r[:len(r)-cut]), " ")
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

func insightMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

func insightListLen(raw any) (int, bool) {
	switch v := raw.(type) {
	case []any:
		return len(v), true
	case []string:
		return len(v), true
	default:
		return 0, false
	}
}

func stringList(raw any) ([]string, bool) {
	switch v := raw.(type) {
	case []string:
		return append([]string{}, v...), true
	case []any:
		out := make([]string, len(v))
		for i, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out[i] = s
		}
		return out, true
	default:
		return nil, false
	}
}
