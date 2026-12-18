// Package organizationrules validates a shared organization rules file.
package organizationrules

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

const (
	MaxBytes          = 256 * 1024
	MaxDocumentBytes  = 1 << 20
	ProjectPath       = ".obstudio/rules.yaml"
	CurrentAPIVersion = "obstudio.rules/v1alpha5"
	maxSafeInteger    = 9007199254740991
)

//go:embed schema.json
var schemaBytes []byte

//go:embed schema-v1alpha4.json
var v4SchemaBytes []byte

//go:embed schema-v1alpha2.json
var legacySchemaBytes []byte

//go:embed schema-v1alpha3.json
var v3SchemaBytes []byte

var compiledSchemas = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	result := map[string]*jsonschema.Schema{}
	for version, data := range map[string][]byte{CurrentAPIVersion: schemaBytes, "obstudio.rules/v1alpha4": v4SchemaBytes, "obstudio.rules/v1alpha3": v3SchemaBytes, "obstudio.rules/v1alpha2": legacySchemaBytes} {
		document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		name := version + ".json"
		if err := c.AddResource(name, document); err != nil {
			return nil, err
		}
		schema, err := c.Compile(name)
		if err != nil {
			return nil, err
		}
		result[version] = schema
	}
	return result, nil
})

type File struct {
	RulesSource *RulesSource `json:"rulesSource,omitempty"`
	APIVersion  string       `json:"apiVersion"`
	Scope       string       `json:"scope,omitempty"`
	Rules       []Rule       `json:"rules"`
	Hash        string       `json:"sha256"`
	Guidance    []Guidance   `json:"guidance,omitempty"`
}

type Guidance struct {
	ID           string   `json:"id"`
	Text         string   `json:"text"`
	Review       string   `json:"review,omitempty"`
	RelatedRules []string `json:"relatedRules,omitempty"`
}

type Rule struct {
	ID          string         `json:"id"`
	Description string         `json:"description"`
	Target      string         `json:"target,omitempty"`
	AppliesTo   string         `json:"appliesTo,omitempty"`
	Cases       []string       `json:"cases"`
	Check       map[string]any `json:"check"`
	RouteFilter *RouteFilter   `json:"routeFilter,omitempty"`
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Validate checks syntax, the closed schema and relationships between fields.
// It validates rule definitions; application verification is a separate operation.
func Validate(data []byte) (*File, error) {
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("rules exceed %d bytes", MaxBytes)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("rules must be UTF-8")
	}
	document, err := decodeRulesDocument(data)
	if err != nil {
		return nil, err
	}
	return validateRulesDocument(data, &document)
}

func decodeRulesDocument(data []byte) (yaml.Node, error) {
	var document yaml.Node
	input, err := rulesYAMLInput(data)
	if err != nil {
		return document, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(input))
	if err := decoder.Decode(&document); err != nil {
		return document, fmt.Errorf("parse rules: %w", err)
	}
	var extra yaml.Node
	switch err := decoder.Decode(&extra); err {
	case nil:
		return document, errors.New("rules must contain exactly one YAML document")
	case io.EOF:
		return document, nil
	default:
		return document, fmt.Errorf("parse rules: %w", err)
	}
}

func validateRulesDocument(data []byte, document *yaml.Node) (*File, error) {
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("rules exceed %d bytes", MaxBytes)
	}
	value, err := nodeValue(document, 0)
	if err != nil {
		return nil, err
	}
	schemas, err := compiledSchemas()
	if err != nil {
		return nil, fmt.Errorf("load rules schema: %w", err)
	}
	object, _ := value.(map[string]any)
	version, _ := object["apiVersion"].(string)
	schema := schemas[version]
	if schema == nil {
		return nil, fmt.Errorf("use apiVersion %s for organization rules (v1alpha2, v1alpha3, and v1alpha4 remain supported)", CurrentAPIVersion)
	}
	if err := schema.Validate(value); err != nil {
		return nil, fmt.Errorf("invalid organization rules: %w", err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var file File
	if err := json.Unmarshal(encoded, &file); err != nil {
		return nil, err
	}
	for index := range file.Guidance {
		file.Guidance[index].Review = guidanceReview(file.Guidance[index].Review)
	}
	if err := validateSemantics(&file); err != nil {
		return nil, err
	}
	file.Hash = Digest(data)
	return &file, nil
}

func rulesYAMLInput(data []byte) ([]byte, error) {
	input := bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	lines := strings.Split(string(input), "\n")
	header, directive := true, false
	for i, line := range lines {
		if strings.HasPrefix(line, "%YAML") {
			if !header || directive {
				return nil, fmt.Errorf("line %d: YAML directive must appear once, before the document", i+1)
			}
			if strings.TrimSpace(strings.SplitN(line, "#", 2)[0]) != "%YAML 1.2" {
				return nil, fmt.Errorf("line %d: use YAML 1.2", i+1)
			}
			directive = true
			lines[i] = ""
		} else if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			header = false
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func guidanceReview(review string) string {
	if review == "" {
		return "agent"
	}
	return review
}

var decimalNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

func nodeValue(node *yaml.Node, depth int) (any, error) {
	errAt := func(message string) (any, error) { return nil, fmt.Errorf("line %d: %s", node.Line, message) }
	if depth > 64 {
		return errAt("rules nesting exceeds 64 levels")
	}
	if node.Anchor != "" || node.Kind == yaml.AliasNode || node.Style&yaml.TaggedStyle != 0 {
		return errAt("anchors, aliases and explicit tags are unsupported")
	}
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) != 1 {
			return errAt("expected a rules document")
		}
		return nodeValue(node.Content[0], depth+1)
	case yaml.MappingNode:
		out := map[string]any{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Tag != "!!str" || key.Anchor != "" || key.Style&yaml.TaggedStyle != 0 {
				return errAt("mapping keys must be plain strings")
			}
			if _, exists := out[key.Value]; exists {
				return errAt("duplicate key " + key.Value)
			}
			value, err := nodeValue(node.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			out[key.Value] = value
		}
		return out, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			value, err := nodeValue(child, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!str":
			return node.Value, nil
		case "!!null":
			return nil, nil
		case "!!bool":
			value, err := strconv.ParseBool(node.Value)
			if err != nil {
				return errAt("use true or false for boolean values")
			}
			return value, nil
		case "!!int", "!!float":
			if !decimalNumber.MatchString(node.Value) {
				return errAt("use decimal JSON-style numbers")
			}
			value, err := strconv.ParseFloat(node.Value, 64)
			if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				return errAt("number must be finite")
			}
			if node.Tag == "!!int" && math.Abs(value) > maxSafeInteger {
				return errAt("integer exceeds the safe range")
			}
			return value, nil
		}
	}
	return errAt("unsupported YAML value")
}

func validateSemantics(file *File) error {
	ids := map[string]bool{}
	ruleIDs := map[string]bool{}
	for _, r := range file.Rules {
		ruleIDs[r.ID] = true
	}
	for _, g := range file.Guidance {
		if ids[g.ID] || ruleIDs[g.ID] {
			return fmt.Errorf("guidance %s: duplicate ID", g.ID)
		}
		ids[g.ID] = true
		for _, id := range g.RelatedRules {
			if !ruleIDs[id] {
				return fmt.Errorf("guidance %s: unknown related rule %s", g.ID, id)
			}
		}
	}
	constraints := map[string][]routeAssertion{}
	for _, rule := range file.Rules {
		fail := func(message string) error { return fmt.Errorf("rule %s: %s", rule.ID, message) }
		if ids[rule.ID] {
			return fail("duplicate rule ID")
		}
		ids[rule.ID] = true
		check := rule.Check
		kind := check["type"].(string)
		if kind == "resource.attributes" {
			if rule.AppliesTo != "" && rule.AppliesTo != "all_applications" {
				return fail("resource checks require appliesTo all_applications")
			}
			if rule.AppliesTo == "" && rule.Target != "service" {
				return fail("resource checks require target service")
			}
		}
		if kind == "metric.required" {
			dataType, _ := check["dataType"].(string)
			_, monotonic := check["monotonic"]
			_, temporality := check["temporality"]
			legacyMetric := file.APIVersion == "obstudio.rules/v1alpha2" || file.APIVersion == "obstudio.rules/v1alpha3" || file.APIVersion == "obstudio.rules/v1alpha4"
			if !legacyMetric {
				if (monotonic || temporality) && dataType == "" {
					return fail("temporality and monotonic constraints require dataType")
				}
				if monotonic && dataType != "sum" {
					return fail("monotonic applies only to sums")
				}
				if temporality && dataType == "gauge" {
					return fail("gauges omit temporality")
				}
			} else if (dataType == "sum") != monotonic {
				return fail("only sums require an explicit monotonic flag")
			}
			if legacyMetric && (dataType != "gauge") != temporality {
				return fail("sums and histograms require temporality; gauges omit it")
			}
		}
		if severity, ok := check["severity"].(map[string]any); ok && severity["min"].(float64) > severity["max"].(float64) {
			return fail("severity min exceeds max")
		}
		if body, ok := check["body"].(map[string]any); ok {
			if err := validateAssertion(body); err != nil {
				return fail("body: " + err.Error())
			}
		}
		attrs, _ := check["attributes"].(map[string]any)
		for name, raw := range attrs {
			assertion := raw.(map[string]any)
			if err := validateAssertion(assertion); err != nil {
				return fail("attribute " + name + ": " + err.Error())
			}
			signals := []any{"signal"}
			if value, ok := check["signals"].([]any); ok {
				signals = value
			}
			selector := check["select"]
			if selector == nil {
				selector = check["name"]
			}
			if selector == nil {
				selector = check["eventName"]
			}
			for _, testCase := range rule.Cases {
				for _, signal := range signals {
					group := rule.AppliesTo
					if group == "" {
						group = rule.Target
					}
					keyBytes, _ := json.Marshal([]any{group, kind, selector, name, testCase, signal})
					key := string(keyBytes)
					scoped := routeAssertion{filter: rule.RouteFilter, assertion: assertion}
					if scoped.conflictsWith(constraints[key]) {
						return fail("conflicting assertions for " + name)
					}
					constraints[key] = append(constraints[key], scoped)
				}
			}
		}
	}
	return nil
}

func validateAssertion(assertion map[string]any) error {
	if assertion["absent"] == true || assertion["present"] == true {
		return nil
	}
	typeName, _ := assertion["type"].(string)
	if assertion["nonEmpty"] == true && typeName != "string" {
		return errors.New("nonEmpty applies to strings")
	}
	if _, prefix := assertion["notPrefix"]; prefix && typeName != "string" {
		return errors.New("notPrefix applies to strings")
	}
	_, exact := assertion["equals"]
	_, allowed := assertion["in"]
	if exact && allowed {
		return errors.New("choose equals or in")
	}
	for _, value := range choices(assertion) {
		if !matches(assertion, value) {
			return errors.New("value conflicts with its declared type or string constraints")
		}
	}
	return nil
}

func choices(assertion map[string]any) []any {
	if value, ok := assertion["equals"]; ok {
		return []any{value}
	}
	value, _ := assertion["in"].([]any)
	return value
}

// Pairwise compatibility alone does not establish a value shared by three or
// more finite sets. Any finite assertion supplies the candidates for the group.
func conflictingChoices(assertions []map[string]any) bool {
	for _, assertion := range assertions {
		values := choices(assertion)
		if values == nil {
			continue
		}
		for _, value := range values {
			accepted := true
			for _, constraint := range assertions {
				if constraint["present"] != true && !matches(constraint, value) {
					accepted = false
					break
				}
			}
			if accepted {
				return false
			}
		}
		return true
	}
	return false
}

func conflict(a, b map[string]any) bool {
	if (a["absent"] == true) != (b["absent"] == true) {
		return true
	}
	if a["absent"] == true {
		return false
	}
	if a["present"] == true || b["present"] == true {
		return false
	}
	at, bt := a["type"].(string), b["type"].(string)
	if at != bt && !(at == "number" && bt == "integer" || at == "integer" && bt == "number") {
		return true
	}
	values := choices(a)
	if values == nil {
		values = choices(b)
	}
	if values == nil {
		return false
	}
	for _, value := range values {
		if matches(a, value) && matches(b, value) {
			return false
		}
	}
	return true
}

func matches(assertion map[string]any, value any) bool {
	valid := false
	switch assertion["type"] {
	case "string":
		text, ok := value.(string)
		valid = ok
		if assertion["nonEmpty"] == true && !nonEmpty(text) {
			return false
		}
		if prefix, ok := assertion["notPrefix"].(string); ok && strings.HasPrefix(text, prefix) {
			return false
		}
	case "boolean":
		_, valid = value.(bool)
	case "number", "integer":
		number, ok := value.(float64)
		valid = ok && !math.IsNaN(number) && !math.IsInf(number, 0)
		if assertion["type"] == "integer" {
			valid = valid && math.Trunc(number) == number && math.Abs(number) <= maxSafeInteger
		}
	}
	if !valid {
		return false
	}
	if exact, ok := assertion["equals"]; ok && exact != value {
		return false
	}
	if allowed, ok := assertion["in"].([]any); ok {
		for _, candidate := range allowed {
			if candidate == value {
				return true
			}
		}
		return false
	}
	return true
}

func nonEmpty(text string) bool {
	for _, r := range text {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) && !unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) {
			return true
		}
	}
	return false
}
