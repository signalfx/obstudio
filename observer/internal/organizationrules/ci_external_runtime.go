package organizationrules

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	RuntimeEvidenceVersion  = "obstudio.runtime-evidence/v1"
	MaxRuntimeEvidenceBytes = 16 << 20
)

type RuntimeEvidence struct {
	APIVersion string                `json:"apiVersion"`
	Platform   string                `json:"platform"`
	Commit     string                `json:"commit"`
	CodeHash   string                `json:"codeHash"`
	RulesHash  string                `json:"rulesHash"`
	TestInputs string                `json:"testInputsHash"`
	Cases      []RuntimeEvidenceCase `json:"cases"`
}

// Each case carries the OTLP JSON export requests from its dedicated receiver.
// Studio derives check outcomes from the approved rules and these payloads.
type RuntimeEvidenceCase struct {
	Target         string            `json:"target"`
	Case           string            `json:"case"`
	Method         string            `json:"method"`
	Path           string            `json:"path"`
	ResponseStatus int               `json:"responseStatus"`
	Started        time.Time         `json:"started"`
	RequestStarted time.Time         `json:"requestStarted"`
	Finished       time.Time         `json:"finished"`
	TraceID        string            `json:"traceId"`
	ParentID       string            `json:"parentId"`
	Sampling       string            `json:"sampling"`
	Isolated       bool              `json:"isolated"`
	Complete       bool              `json:"complete"`
	Dropped        uint64            `json:"dropped"`
	Rejected       uint64            `json:"rejected"`
	Traces         []json.RawMessage `json:"traces,omitempty"`
	Metrics        []json.RawMessage `json:"metrics,omitempty"`
	Logs           []json.RawMessage `json:"logs,omitempty"`
}

func DecodeRuntimeEvidence(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("runtime evidence must contain a single JSON value with the supported fields")
	}
	return nil
}

type runtimeEvidenceKey struct {
	target   string
	scenario string
}

func CheckExternalRuntime(evidence RuntimeEvidence, inputs TestInputs, bindings Bindings, rules *File, expected []CIInstrumentationCheck) *CIRuntimeSummary {
	result := &CIRuntimeSummary{Status: "BLOCKED"}
	if evidence.APIVersion != RuntimeEvidenceVersion ||
		(evidence.Platform != "windows" && evidence.Platform != "darwin" && evidence.Platform != "linux") {
		result.Reason = "Runtime evidence format or runner platform is unsupported"
		return result
	}
	if bindings.Code == "" || evidence.Commit != bindings.Commit || evidence.CodeHash != bindings.Code ||
		evidence.RulesHash != bindings.Rules || evidence.TestInputs != bindings.TestInputs {
		result.Reason = "Runtime evidence does not match the candidate commit, code, approved rules, or test inputs"
		return result
	}
	// Resolve cases only from the audited plan. Ignore captures for unplanned
	// routes and treat duplicate rows for a planned request as ambiguous.
	planned := make(map[runtimeEvidenceKey]bool)
	incompleteAudit := false
	for _, check := range expected {
		if check.RuleID == "" && check.Status == "BLOCKED" {
			incompleteAudit = true
		}
		if check.Case != "" && check.Status != "NOT_APPLICABLE" {
			key := runtimeEvidenceKey{check.Target.ID, check.Case}
			planned[key] = true
		}
	}
	if len(planned) == 0 {
		result.Status, result.Reason = "NOT_RUN", "The source audit has no runtime checks to evaluate"
		if incompleteAudit {
			result.Status, result.Reason = "BLOCKED", "The source audit could not establish complete runtime coverage"
		}
		return result
	}
	requests := map[runtimeEvidenceKey][]RequestInput{}
	for _, request := range inputs.Requests {
		key := runtimeEvidenceKey{request.Target, request.Case}
		if planned[key] {
			requests[key] = append(requests[key], request)
		}
	}
	records := map[runtimeEvidenceKey][]RuntimeEvidenceCase{}
	traceContexts := map[string]int{}
	for _, record := range evidence.Cases {
		key := runtimeEvidenceKey{record.Target, record.Case}
		if planned[key] {
			records[key] = append(records[key], record)
			traceContexts[record.traceContext()]++
		}
	}
	type caseResult struct {
		capture Capture
		err     string
	}
	cases := map[runtimeEvidenceKey]caseResult{}
	ruleByID := make(map[string]Rule, len(rules.Rules))
	for _, rule := range rules.Rules {
		ruleByID[rule.ID] = rule
	}
	result.Status, result.Reason = "PASS", "Submitted runtime evidence from "+evidence.Platform+" CI"
	if incompleteAudit {
		result.Status, result.Reason = "BLOCKED", "The source audit could not establish complete runtime coverage"
	}
	for _, check := range expected {
		if check.Status == "NOT_APPLICABLE" {
			result.Checks = append(result.Checks, CIRuntimeCheck{RuleID: check.RuleID, Status: "NOT_APPLICABLE", Reason: NoMatchingRouteReason})
			continue
		}
		key := runtimeEvidenceKey{check.Target.ID, check.Case}
		if !planned[key] {
			continue
		}
		current, evaluated := cases[key]
		if !evaluated {
			switch {
			case len(requests[key]) != 1:
				current.err = "Runtime check needs one approved request for this target and test case"
			case len(records[key]) != 1:
				current.err = "Runtime check needs one captured result for this target and test case"
			case traceContexts[records[key][0].traceContext()] != 1:
				current.err = "Runtime checks cannot reuse the same request trace context"
			default:
				var err error
				current.capture, err = records[key][0].capture(requests[key][0], check.Target)
				if err != nil {
					current.err = err.Error()
				}
			}
			cases[key] = current
		}
		row := CIRuntimeCheck{RuleID: check.RuleID, Target: check.Target, Case: check.Case, Status: "BLOCKED", Reason: current.err}
		if current.err == "" {
			if rule, found := ruleByID[check.RuleID]; found {
				row.Status, row.Reason = evaluateExternalRuntime(rule, check, current.capture)
				row.CaptureComplete, row.RequestStarted = current.capture.Complete, current.capture.RequestStarted
			} else {
				row.Reason = "Runtime check refers to an unavailable organization rule"
			}
		}
		result.Checks = append(result.Checks, row)
		if row.Status == "FAIL" || (row.Status == "BLOCKED" && result.Status != "FAIL") {
			result.Status = row.Status
		}
	}
	return result
}

func (record RuntimeEvidenceCase) traceContext() string {
	return strings.ToLower(record.TraceID + ":" + record.ParentID)
}

func (record RuntimeEvidenceCase) capture(request RequestInput, target Target) (Capture, error) {
	uri, err := parseLocalRequestURI(request.Path)
	if err != nil || record.Method != request.Method ||
		record.Path != request.Path || (target.Method != "" && record.Method != target.Method) {
		return Capture{}, errors.New("Captured request does not match the approved test method and path")
	}
	if target.Route != "" && !templatedRuntimeRoute(target.Route) && uri.Path != target.Route {
		return Capture{}, errors.New("Approved test path does not match the audited route")
	}
	expected, err := request.responseExpectation()
	if err != nil {
		return Capture{}, err
	}
	if err := expected.check(record.ResponseStatus); err != nil {
		return Capture{}, err
	}
	requestStarted := record.RequestStarted.UnixNano()
	started := record.Started.UnixNano()
	finished := record.Finished.UnixNano()
	if started <= 0 || requestStarted < started || finished <= requestStarted ||
		!record.Started.Equal(time.Unix(0, started)) || !record.RequestStarted.Equal(time.Unix(0, requestStarted)) ||
		!record.Finished.Equal(time.Unix(0, finished)) {
		return Capture{}, errors.New("Runtime evidence has an invalid capture window")
	}
	if !validEvidenceID(record.TraceID, 16) || !validEvidenceID(record.ParentID, 8) {
		return Capture{}, errors.New("Runtime evidence needs an injected trace ID and parent span ID")
	}
	if record.Sampling != "always_on" {
		return Capture{}, errors.New("Capture sampling was applied or could not be determined")
	}
	receiver := NewRawCapture(Capture{
		Sampling: record.Sampling, Isolated: record.Isolated, Dropped: record.Dropped, Rejected: record.Rejected,
		Started: uint64(started), RequestStarted: uint64(requestStarted),
		TraceID: strings.ToLower(record.TraceID), ParentID: strings.ToLower(record.ParentID),
	})
	for _, signal := range []struct {
		path     string
		payloads []json.RawMessage
	}{
		{"/v1/traces", record.Traces}, {"/v1/metrics", record.Metrics}, {"/v1/logs", record.Logs},
	} {
		for _, payload := range signal.payloads {
			if err := receiver.ingest(signal.path, false, payload); err != nil {
				return Capture{}, err
			}
		}
	}
	result := receiver.Snapshot(record.Complete)
	result.Observations = slices.DeleteFunc(result.Observations, func(row Observation) bool {
		timestamp := row.Time
		if row.Signal == "logs" && timestamp == 0 {
			timestamp = row.ObservedTime
		}
		return timestamp > uint64(finished)
	})
	return result, nil
}

func templatedRuntimeRoute(route string) bool {
	return strings.ContainsAny(route, "{}[]*:+<>?")
}

func evaluateExternalRuntime(rule Rule, check CIInstrumentationCheck, capture Capture) (string, string) {
	status, reason := Evaluate(RequiredCheck{Rule: rule, Target: check.Target, Case: check.Case}, capture)
	if status == "BLOCKED" || !templatedRuntimeRoute(check.Target.Route) {
		return status, reason
	}
	// Metric and entry-span checks already match the observed route template.
	selector, _ := rule.Check["select"].(map[string]any)
	if rule.Check["type"] == "metric.required" || rule.Check["type"] == "span.required" && selector["role"] == "entry" {
		return status, reason
	}
	matches := 0
	for _, row := range capture.Observations {
		if row.Signal == "traces" && row.Time >= capture.RequestStarted && row.Resource["service.name"] == check.Target.Service &&
			row.TraceID == capture.TraceID && row.ParentID == capture.ParentID && targetAttributes(check.Target, row.Attributes) {
			matches++
		}
	}
	if matches != 1 {
		return "BLOCKED", "Runtime evidence needs one request entry span to confirm the audited route template"
	}
	return status, reason
}

func validEvidenceID(value string, size int) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == size && slices.ContainsFunc(raw, func(b byte) bool { return b != 0 })
}
