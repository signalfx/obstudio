package main

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func organizationVerificationFindings(bindings organizationrules.Bindings, prior map[string]map[string]json.RawMessage, report organizationrules.Verification) []map[string]json.RawMessage {
	groups := map[string][]organizationrules.RequiredCheck{}
	for _, check := range report.Checks {
		id := check.FindingID
		if id == "" && report.AuditVersion >= 2 {
			continue
		}
		if id == "" {
			raw, _ := json.Marshal([]string{check.Rule.ID, check.Target.ID, check.Case})
			id = "ORG-" + organizationrules.Digest(raw)[:16]
		}
		groups[id] = append(groups[id], check)
	}
	ids := []string{}
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	findings := make([]map[string]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		checks := groups[id]
		sort.Slice(checks, func(i, j int) bool { return checks[i].ID < checks[j].ID })
		finding := map[string]json.RawMessage{}
		for k, v := range prior[id] {
			finding[k] = v
		}
		put := func(k string, v any) { finding[k], _ = json.Marshal(v) }
		put("id", id)
		put("ruleId", checks[0].Rule.ID)
		put("target", checks[0].Target)
		put("case", checks[0].Case)
		if _, ok := finding["codeChanges"]; !ok {
			put("codeChanges", []string{})
		}
		status := "PASS"
		reasons, gaps := map[string]bool{}, map[string]bool{}
		for _, check := range checks {
			current, reason := "BLOCKED", "required check has no completed attempt"
			if len(check.Attempts) > 0 {
				last := check.Attempts[len(check.Attempts)-1]
				if last.Bindings == bindings {
					current, reason = last.Status, last.Reason
				} else {
					reason = "verification applies to earlier inputs"
				}
			}
			if check.Blocked != "" {
				current, reason = "BLOCKED", check.Blocked
			}
			reportStatus, reportReason := report.Status, report.Reason
			if len(report.Guidance) > 0 {
				reportStatus, reportReason = report.ChecksStatus, report.ChecksReason
			}
			if report.Bindings != bindings {
				current, reason = "BLOCKED", "verification applies to earlier inputs"
			} else if reportReason != "" && reportStatus == "BLOCKED" {
				current, reason = "BLOCKED", reportReason
			}
			if current == "FAIL" {
				status = "FAIL"
				gaps[reason] = true
			} else if current != "PASS" && status != "FAIL" {
				status = "BLOCKED"
			}
			if reason != "" {
				reasons[reason] = true
			}
		}
		ordered := func(values map[string]bool) []string {
			result := []string{}
			for value := range values {
				result = append(result, value)
			}
			sort.Strings(result)
			return result
		}
		put("verificationStatus", status)
		put("verificationReason", strings.Join(ordered(reasons), "; "))
		put("remainingGaps", ordered(gaps))
		put("checks", checks)
		findings = append(findings, finding)
	}
	return findings
}
