package organizationrules

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

type Target struct {
	ID        string   `json:"id"`
	Service   string   `json:"service"`
	ServiceID string   `json:"serviceId,omitempty"`
	Method    string   `json:"method,omitempty"`
	Route     string   `json:"route,omitempty"`
	Code      []string `json:"code"`
}

// Inventory is recorded by audit before telemetry is collected. Completeness
// must be explicit; an absent route list is never interpreted as full coverage.
type Inventory struct {
	Complete     bool     `json:"complete"`
	CodeHash     string   `json:"codeHash"`
	Applications []Target `json:"applications"`
	Routes       []Target `json:"routes"`
	Limitations  []string `json:"limitations,omitempty"`
}

// Validate checks the inventory identity and structure before using its targets.
func (inventory Inventory) Validate(codeHash string) error {
	var problem string
	if inventory.CodeHash == "" || inventory.CodeHash != codeHash {
		problem = "audit inventory describes different code; refresh audit"
	}
	services, ids := map[string]Target{}, map[string]bool{}
	for _, app := range inventory.Applications {
		if app.ID == "" || app.Service == "" || len(app.Code) == 0 || services[app.ID].ID != "" || ids["service:"+app.Service] {
			problem = "audit applications need unique IDs, service names and code locations"
		}
		services[app.ID] = app
		ids["service:"+app.Service] = true
	}
	ids = map[string]bool{}
	for _, route := range inventory.Routes {
		app := services[route.ServiceID]
		key := route.Service + ":" + route.Method + ":" + route.Route
		if route.ID == "" || ids[route.ID] || ids[key] || app.ID == "" || app.Service != route.Service || route.Method == "" || route.Method != strings.ToUpper(route.Method) || route.Route == "" || len(route.Code) == 0 {
			problem = "audit routes need unique IDs, method, pattern, code and owning service"
		}
		ids[route.ID] = true
		ids[key] = true
	}
	if problem != "" {
		return errors.New(problem)
	}
	return nil
}

type Bindings struct {
	Rules         string `json:"rules"`
	Code          string `json:"code"`
	Audit         string `json:"audit"`
	TestInputs    string `json:"testInputs"`
	Configuration string `json:"configuration"`
	Verifier      string `json:"verifier"`
	Commit        string `json:"commit"`
}

type Attempt struct {
	Bindings Bindings  `json:"bindings"`
	Rule     Rule      `json:"rule"`
	Target   Target    `json:"target"`
	Status   string    `json:"status"`
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
	Capture  *Capture  `json:"capture,omitempty"`
}

type RequiredCheck struct {
	ID        string    `json:"id"`
	FindingID string    `json:"findingId"`
	Rule      Rule      `json:"rule"`
	Target    Target    `json:"target"`
	Case      string    `json:"case"`
	Blocked   string    `json:"blocked,omitempty"`
	Attempts  []Attempt `json:"attempts"`
}

func (check RequiredCheck) result(current Bindings) (string, string) {
	if check.Blocked != "" {
		return "BLOCKED", check.Blocked
	}
	if len(check.Attempts) == 0 {
		return "BLOCKED", "Verification has not run for this check"
	}
	last := check.Attempts[len(check.Attempts)-1]
	if last.Bindings != current {
		return "BLOCKED", "Verification inputs changed; rerun this check"
	}
	switch last.Status {
	case "PASS", "FAIL", "BLOCKED":
		return last.Status, last.Reason
	default:
		return "BLOCKED", "Saved verification status is unrecognized; rerun this check"
	}
}

// An audited method must identify one method, not an all-methods placeholder.
var auditedHTTPMethod = regexp.MustCompile(`^[A-Z][A-Z0-9!#$%&'*+.^_` + "`" + `|~-]{0,31}$`)

var auditedHTTPRoute = regexp.MustCompile(`^(/[^\x00-\x1F\x7F]*|\*)$`)

const NoMatchingRouteReason = "No matching HTTP route was found in the complete audit"

type Verification struct {
	routeInventory     *Inventory
	AuditVersion       int                  `json:"auditVersion,omitempty"`
	RulesSource        *RulesSource         `json:"rulesSource,omitempty"`
	Status             string               `json:"status"`
	Reason             string               `json:"reason,omitempty"`
	Bindings           Bindings             `json:"bindings"`
	CurrentBindings    *Bindings            `json:"currentBindings,omitempty"`
	Checks             []RequiredCheck      `json:"checks"`
	NotApplicableRules []string             `json:"notApplicableRules,omitempty"`
	Guidance           []GuidanceAssessment `json:"guidance,omitempty"`
	ChecksStatus       string               `json:"checksStatus,omitempty"`
	ChecksReason       string               `json:"checksReason,omitempty"`
	GuidanceStatus     string               `json:"guidanceStatus,omitempty"`
}

func (rule Rule) appliesToRoutes() bool {
	return rule.AppliesTo == "all_http_routes" || rule.Target == "http.route"
}

// Plan expands every rule x target x case without consulting observations.
func Plan(file *File, inventory Inventory, bindings Bindings) Verification {
	return planChecks(file, inventory, bindings, true)
}

// PlanSourceAudit enumerates discovered targets for source review. It preserves
// structural and freshness checks; Plan still requires complete runtime scope.
func PlanSourceAudit(file *File, inventory Inventory, bindings Bindings) Verification {
	return planChecks(file, inventory, bindings, false)
}

func planChecks(file *File, inventory Inventory, bindings Bindings, requireComplete bool) Verification {
	scope := inventory
	scope.Applications = append([]Target(nil), inventory.Applications...)
	scope.Routes = append([]Target(nil), inventory.Routes...)
	report := Verification{routeInventory: &scope, RulesSource: file.RulesSource, Status: "BLOCKED", Bindings: bindings, Checks: []RequiredCheck{}}
	for _, g := range file.Guidance {
		report.Guidance = append(report.Guidance, GuidanceAssessment{ID: g.ID, Text: g.Text, Review: guidanceReview(g.Review), Status: "not_assessed", Reason: "Written rule has not been reviewed against current code", Bindings: bindings})
	}
	problem := ""
	if requireComplete && !inventory.Complete {
		problem = "audit inventory is incomplete"
	}
	if err := inventory.Validate(bindings.Code); err != nil {
		problem = err.Error()
	}
	for _, rule := range file.Rules {
		targets := inventory.Applications
		if rule.appliesToRoutes() {
			targets = inventory.Routes
		}
		var filterProblem string
		filter := rule.RouteFilter
		if filter != nil {
			targets = slices.DeleteFunc(slices.Clone(targets), func(target Target) bool {
				methodKnown := auditedHTTPMethod.MatchString(target.Method)
				routeKnown := auditedHTTPRoute.MatchString(target.Route)
				if !methodKnown || !routeKnown {
					if (!methodKnown || filter.matchesMethod(target.Method)) &&
						(!routeKnown || filter.matchesTemplate(target.Route)) {
						filterProblem = "audit routes need explicit HTTP methods and templates to evaluate this filter"
					}
					return true
				}
				return !filter.matches(target.Method, target.Route)
			})
		}
		if len(targets) == 0 || filterProblem != "" && problem == "" {
			if filter != nil && filter.WhenPresent && problem == "" && filterProblem == "" && inventory.Complete && inventory.Routes != nil {
				report.NotApplicableRules = append(report.NotApplicableRules, rule.ID)
				continue
			}
			targets = append(targets, Target{ID: "missing-target"})
		}
		for _, target := range targets {
			for _, testCase := range rule.Cases {
				blocked := problem
				if target.ID == "missing-target" {
					switch {
					case filter == nil:
						blocked = "rule has no audited application or route"
					case blocked != "":
					case filterProblem != "":
						blocked = filterProblem
					case filter.WhenPresent:
						blocked = "audit inventory is incomplete; cannot determine whether the route exists"
					default:
						blocked = "route filter matches no audited HTTP route"
					}
				}
				key, _ := json.Marshal([]string{rule.ID, target.ID, target.ServiceID, target.Service, target.Method, target.Route, testCase})
				id := Digest(key)
				report.Checks = append(report.Checks, RequiredCheck{ID: id, FindingID: "ORG-" + id[:16], Rule: rule, Target: target, Case: testCase, Blocked: blocked, Attempts: []Attempt{}})
			}
		}
	}
	return report
}

// Observation retains raw OTLP scalar types, including integer versus double,
// rather than the display-oriented explorer store's string representation.
type Observation struct {
	Signal         string         `json:"signal"`
	Resource       map[string]any `json:"resource"`
	ResourceTypes  map[string]any `json:"resourceTypes"`
	Attributes     map[string]any `json:"attributes"`
	AttributeTypes map[string]any `json:"attributeTypes"`
	Name           string         `json:"name"`
	TraceID        string         `json:"traceId,omitempty"`
	SpanID         string         `json:"spanId,omitempty"`
	ParentID       string         `json:"parentId,omitempty"`
	Kind           string         `json:"kind,omitempty"`
	Status         string         `json:"status,omitempty"`
	Severity       int            `json:"severity,omitempty"`
	Body           any            `json:"body,omitempty"`
	BodyType       any            `json:"bodyType,omitempty"`
	DataType       string         `json:"dataType,omitempty"`
	Unit           string         `json:"unit,omitempty"`
	Temporality    string         `json:"temporality,omitempty"`
	Monotonic      bool           `json:"monotonic,omitempty"`
	Start          uint64         `json:"start,omitempty"`
	Time           uint64         `json:"time"`
	ObservedTime   uint64         `json:"observedTime,omitempty"`
	Value          any            `json:"value,omitempty"`
	ValueType      string         `json:"valueType,omitempty"`
}

type Capture struct {
	Artifact string `json:"artifact"`
	Complete bool   `json:"complete"`
	Sampling string `json:"sampling"`
	Dropped  uint64 `json:"dropped"`
	Rejected uint64 `json:"rejected"`
	// Isolated describes a dedicated telemetry receiver for a fresh process.
	// A local process runs with the developer's filesystem and network access.
	Isolated       bool          `json:"isolated"`
	Started        uint64        `json:"started"`
	RequestStarted uint64        `json:"requestStarted"`
	TraceID        string        `json:"traceId"`
	ParentID       string        `json:"parentId"`
	Observations   []Observation `json:"observations"`
}

func Evaluate(check RequiredCheck, capture Capture) (string, string) {
	if check.Blocked != "" {
		return "BLOCKED", check.Blocked
	}
	if !capture.Complete {
		return "BLOCKED", "application exporter flush and OTLP capture did not complete"
	}
	if capture.Sampling != "always_on" {
		return "BLOCKED", "capture sampling is applied or unknown: " + capture.Sampling
	}
	if capture.Dropped != 0 {
		return "BLOCKED", fmt.Sprintf("capture reports %d dropped records, attributes, events or links", capture.Dropped)
	}
	if capture.Rejected != 0 {
		return "BLOCKED", fmt.Sprintf("capture rejected %d OTLP payloads or unsupported streams", capture.Rejected)
	}
	if !capture.Isolated {
		return "BLOCKED", "verification did not use a dedicated telemetry capture"
	}
	if capture.Started == 0 || capture.RequestStarted < capture.Started {
		return "BLOCKED", "capture lacks a valid fresh request window"
	}
	if len(capture.TraceID) != 32 || len(capture.ParentID) != 16 {
		return "BLOCKED", "capture lacks injected request trace context"
	}
	typeName, _ := check.Rule.Check["type"].(string)
	selector, _ := check.Rule.Check["select"].(map[string]any)
	needsEntry := typeName == "span.required" && selector["role"] == "entry" || typeName == "log.required" && check.Rule.Check["traceContext"] == "entry_span"
	var entries []Observation
	if needsEntry {
		for _, row := range capture.Observations {
			if row.Signal == "traces" && row.Time >= capture.RequestStarted && row.Resource["service.name"] == check.Target.Service && row.TraceID == capture.TraceID && row.ParentID == capture.ParentID && targetAttributes(check.Target, row.Attributes) {
				entries = append(entries, row)
			}
		}
	}
	if len(entries) > 1 {
		return "BLOCKED", "multiple request entry spans make correlation ambiguous"
	}
	var selected []Observation
	if typeName == "span.required" && selector["role"] == "entry" && len(entries) != 1 {
		return "FAIL", "request entry span is missing for the audited route"
	}
	for _, row := range capture.Observations {
		if typeName != "resource.attributes" && row.Resource["service.name"] != check.Target.Service {
			continue
		}
		timestamp := row.Time
		if row.Signal == "logs" && timestamp == 0 {
			timestamp = row.ObservedTime
		}
		if timestamp < capture.RequestStarted {
			continue
		}
		switch row.Signal {
		case "traces":
			if typeName != "resource.attributes" && row.TraceID != capture.TraceID {
				continue
			}
		case "logs":
			if check.Rule.Check["traceContext"] == "entry_span" && row.TraceID != capture.TraceID {
				continue
			}
		case "metrics":
			if row.Start < capture.Started && row.DataType != "gauge" {
				continue
			}
			if !targetAttributes(check.Target, row.Attributes) {
				continue
			}
		default:
			continue
		}
		switch typeName {
		case "resource.attributes":
			selected = append(selected, row)
		case "span.required":
			if row.Signal == "traces" && (selector["role"] == "entry" && len(entries) == 1 && row.SpanID == entries[0].SpanID || selector["name"] == row.Name) {
				selected = append(selected, row)
			}
		case "metric.required":
			if row.Signal == "metrics" && row.Name == check.Rule.Check["name"] {
				selected = append(selected, row)
			}
		case "log.required":
			if row.Signal == "logs" && row.Name == check.Rule.Check["eventName"] {
				selected = append(selected, row)
			}
		}
	}
	if typeName == "resource.attributes" {
		for _, signal := range check.Rule.Check["signals"].([]any) {
			count := 0
			for _, row := range selected {
				if row.Signal == signal {
					count++
					if reason := assertAttributes(check.Rule.Check["attributes"], row.Resource, row.ResourceTypes); reason != "" {
						return "FAIL", fmt.Sprintf("%s resource: %s", signal, reason)
					}
				}
			}
			if count == 0 {
				return "FAIL", fmt.Sprintf("missing %s resource evidence", signal)
			}
		}
		return "PASS", "required resource attributes observed in every selected signal"
	}
	if len(selected) == 0 {
		return "FAIL", "required signal missing from completed dedicated capture"
	}
	for _, row := range selected {
		if reason := assertAttributes(check.Rule.Check["attributes"], row.Attributes, row.AttributeTypes); reason != "" {
			return "FAIL", reason
		}
		switch typeName {
		case "span.required":
			if kind, ok := check.Rule.Check["kind"]; ok && row.Kind != kind {
				return "FAIL", "span kind differs"
			}
			if status, ok := check.Rule.Check["status"]; ok && row.Status != status {
				return "FAIL", "span status differs"
			}
		case "metric.required":
			if dataType, ok := check.Rule.Check["dataType"]; ok && row.DataType != dataType {
				return "FAIL", "metric data type differs"
			}
			if unit, ok := check.Rule.Check["unit"]; ok && row.Unit != unit {
				return "FAIL", "metric unit differs"
			}
			if temporal, ok := check.Rule.Check["temporality"]; ok && row.Temporality != temporal {
				return "FAIL", "metric temporality differs"
			}
			if monotonic, ok := check.Rule.Check["monotonic"]; ok && (row.DataType != "sum" || row.Monotonic != monotonic) {
				return "FAIL", "metric monotonic flag differs"
			}
		case "log.required":
			if severity, ok := check.Rule.Check["severity"].(map[string]any); ok {
				if row.Severity < int(severity["min"].(float64)) || row.Severity > int(severity["max"].(float64)) {
					return "FAIL", "log severity outside required range"
				}
			}
			if body, ok := check.Rule.Check["body"].(map[string]any); ok && !matchesTyped(body, row.Body, row.BodyType) {
				return "FAIL", "log body differs from required scalar assertion"
			}
			if check.Rule.Check["traceContext"] == "entry_span" && (len(entries) != 1 || row.SpanID != entries[0].SpanID) {
				return "FAIL", "log is not correlated to the request entry span"
			}
		default:
			return "BLOCKED", "unsupported check type"
		}
	}
	return "PASS", "required signal and assertions observed"
}

func targetAttributes(target Target, attrs map[string]any) bool {
	if target.Route == "" {
		return true
	}
	return attrs["http.route"] == target.Route && attrs["http.request.method"] == target.Method
}

func assertAttributes(raw any, attrs, types map[string]any) string {
	assertions, _ := raw.(map[string]any)
	keys := make([]string, 0, len(assertions))
	for key := range assertions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		assertion := assertions[key].(map[string]any)
		value, present := attrs[key]
		if assertion["absent"] == true {
			if present {
				return "attribute " + key + " must be absent"
			}
			continue
		}
		if !present || !matchesTyped(assertion, value, types[key]) {
			return "attribute " + key + " is missing or fails its typed assertion"
		}
	}
	return ""
}

func matchesTyped(assertion map[string]any, value any, capturedTypes ...any) bool {
	if assertion["present"] == true {
		return true
	}
	if len(capturedTypes) > 0 && capturedTypes[0] != nil {
		capturedType, _ := capturedTypes[0].(string)
		validType := false
		switch assertion["type"] {
		case "integer":
			validType = capturedType == "Int"
		case "number":
			validType = capturedType == "Int" || capturedType == "Double"
		case "string":
			validType = capturedType == "Str"
		case "boolean":
			validType = capturedType == "Bool"
		}
		if !validType {
			return false
		}
	}
	switch v := value.(type) {
	case int64:
		return matchesInteger(assertion, v)
	case int:
		return matchesInteger(assertion, int64(v))
	case json.Number:
		if integer, err := v.Int64(); err == nil {
			return matchesInteger(assertion, integer)
		}
		f, err := v.Float64()
		if err != nil {
			return false
		}
		value = f
	}
	// Reject arrays/maps before matches compares scalar equality.
	if value != nil && !reflect.TypeOf(value).Comparable() {
		return false
	}
	return matches(assertion, value)
}

func matchesInteger(assertion map[string]any, value int64) bool {
	if assertion["type"] != "integer" && assertion["type"] != "number" {
		return false
	}
	equal := func(candidate any) bool {
		number, ok := candidate.(float64)
		return ok && number >= -0x1p63 && number < 0x1p63 && number == float64(int64(number)) && value == int64(number)
	}
	if exact, ok := assertion["equals"]; ok && !equal(exact) {
		return false
	}
	if allowed, ok := assertion["in"].([]any); ok {
		for _, candidate := range allowed {
			if equal(candidate) {
				return true
			}
		}
		return false
	}
	return true
}

// Finish requires a current PASS for every unblocked planned check. Resumed
// history cannot complete a stale or currently blocked plan.
func (report *Verification) Finish(current Bindings) {
	report.CurrentBindings = &current
	defer func() {
		if len(report.Guidance) == 0 {
			return
		}
		report.ChecksStatus = report.Status
		report.ChecksReason = report.Reason
		if len(report.Checks) == 0 && current == report.Bindings {
			report.ChecksStatus = "NOT_RUN"
		}
		report.GuidanceStatus = "agent_reviewed"
		for _, g := range report.Guidance {
			if report.Bindings != current || !guidanceHasCurrentEvidence(g, current) {
				report.GuidanceStatus = "not_assessed"
				continue
			}
			if g.Status != "agent_reviewed" && g.Status != "not_applicable" {
				report.GuidanceStatus = "not_assessed"
			}
			if g.Status == "concern" {
				report.GuidanceStatus = "concern"
				break
			}
		}
		if report.GuidanceStatus == "concern" {
			report.Status = "FAIL"
			report.Reason = "Written-rule review found unresolved concerns"
			return
		}
		if report.GuidanceStatus != "agent_reviewed" || current != report.Bindings {
			if report.Status != "FAIL" {
				report.Status = "BLOCKED"
				report.Reason = "Written rules need a current review with evidence"
			}
			return
		}
		if report.ChecksStatus == "PASS" || report.ChecksStatus == "NOT_RUN" {
			report.Status = "REVIEWED"
			report.Reason = "Written rules were reviewed by an agent; machine-check results are reported separately"
		}
	}()
	report.Status = "PASS"
	report.Reason = ""
	if current != report.Bindings || len(report.Checks) == 0 && len(report.NotApplicableRules) == 0 {
		report.Status = "BLOCKED"
		report.Reason = "verification inputs changed or no required checks were enumerated; refresh audit and rerun"
		return
	}
	if len(report.Checks) == 0 {
		report.Reason = "No organization rule matched the audited routes"
	}
	for _, check := range report.Checks {
		status, _ := check.result(current)
		switch status {
		case "FAIL":
			report.Status = "FAIL"
		case "BLOCKED":
			if report.Status != "FAIL" {
				report.Status = "BLOCKED"
			}
		}
	}
}
