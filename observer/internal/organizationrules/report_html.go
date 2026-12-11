package organizationrules

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"sort"
	"strings"

	xhtml "golang.org/x/net/html"
)

func FindingLabels(auditPath string, roots ...string) (map[string]string, error) {
	labels := map[string]string{}
	data, err := ReadReport(auditPath, roots...)
	if errors.Is(err, os.ErrNotExist) {
		return labels, nil
	}
	if err != nil {
		return nil, err
	}
	var audit struct {
		Kind         string `json:"kind"`
		Organization struct {
			Findings []struct {
				ID       string `json:"id"`
				Priority string `json:"priority"`
			} `json:"auditFindings"`
		} `json:"organization_rules"`
	}
	if err := json.Unmarshal(data, &audit); err != nil {
		return nil, err
	}
	if audit.Kind != "otel-audit" {
		return labels, nil
	}
	rank := map[string]int{"required": 0, "recommended": 1, "deferred": 2}
	seen := map[string]bool{}
	for _, finding := range audit.Organization.Findings {
		if _, ok := rank[finding.Priority]; !ok || finding.ID == "" || seen[finding.ID] {
			return nil, errors.New("organization report labels require unique findings with valid priorities")
		}
		seen[finding.ID] = true
	}
	sort.SliceStable(audit.Organization.Findings, func(i, j int) bool {
		return rank[audit.Organization.Findings[i].Priority] < rank[audit.Organization.Findings[j].Priority]
	})
	for i, finding := range audit.Organization.Findings {
		labels[finding.ID] = fmt.Sprintf("org-%d", i+1)
	}
	return labels, nil
}

func reportFindingLabels(root, jsonPath string, supplied []map[string]string) (map[string]string, error) {
	if len(supplied) > 0 {
		return supplied[0], nil
	}
	return FindingLabels(filepath.Join(filepath.Dir(jsonPath), "otel-audit.json"), root)
}

func reportFindingLabel(labels map[string]string, id string) string {
	if label := labels[id]; label != "" {
		return label
	}
	return id
}

func WriteGuidanceReportHTML(jsonPath string, report GuidanceReport, suppliedLabels ...map[string]string) error {
	if err := checkReportDirectory(jsonPath); err != nil {
		return err
	}
	return WriteGuidanceReportHTMLAt(filepath.Dir(jsonPath), jsonPath, report, suppliedLabels...)
}

func WriteGuidanceReportHTMLAt(root, jsonPath string, report GuidanceReport, suppliedLabels ...map[string]string) error {
	names := map[string]string{"otel-audit.json": "otel.html", "otel-instrumentation.json": "otel-instrumentation.html", "otel-verify.json": "otel-verify.html"}
	name, ok := names[filepath.Base(jsonPath)]
	if !ok {
		return nil
	}
	labels, err := reportFindingLabels(root, jsonPath, suppliedLabels)
	if err != nil {
		return err
	}
	path := filepath.Join(filepath.Dir(jsonPath), name)
	pinned, err := openReportPath(path, true, root)
	if err != nil {
		return err
	}
	defer pinned.directory.Close()
	data, err := pinned.read(8 << 20)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	const start = "<!-- obstudio-organization-guidance:start -->"
	const end = "<!-- obstudio-organization-guidance:end -->"
	if len(report.Guidance) == 0 {
		text := string(data)
		if a := strings.Index(text, start); a >= 0 {
			b := strings.Index(text[a:], end)
			if b < 0 {
				return errors.New("incomplete guidance HTML section")
			}
			return pinned.write([]byte(text[:a]+text[a+b+len(end):]), true)
		}
		return nil
	}
	items := append([]GuidanceAssessment{}, report.Guidance...)
	for index := range items {
		status := items[index].Status
		if !guidanceHasCurrentEvidence(items[index], report.Bindings) || status != "agent_reviewed" && status != "concern" && status != "not_applicable" {
			items[index].Status = "not_assessed"
		}
	}
	status := SummarizeGuidance(items)
	switch report.Status {
	case "BLOCKED", "FAIL", "not_assessed":
		status = report.Status
	case "concern":
		if status == "agent_reviewed" {
			status = "concern"
		}
	case "", "agent_reviewed", "not_applicable", "REVIEWED":
	default:
		status = "not_assessed"
	}
	statusNames := map[string]string{"agent_reviewed": "Agent reviewed", "concern": "Concern", "not_assessed": "Needs evidence", "not_applicable": "Not applicable", "BLOCKED": "BLOCKED", "FAIL": "FAIL"}
	var section strings.Builder
	fmt.Fprint(&section, start, "<section><h2>Written organization rules</h2><p>Agent review with source evidence; machine-check results are reported separately.</p>")
	fmt.Fprintf(&section, "<p>Status: <strong>%s</strong></p>", html.EscapeString(statusNames[status]))
	fmt.Fprintf(&section, `<p>Rules: <code>%s</code><br>Code: <code>%s</code><br><a href="%s">Full review record (JSON)</a></p>`, html.EscapeString(report.Bindings.Rules), html.EscapeString(report.Bindings.Code), html.EscapeString(filepath.Base(jsonPath)))
	for index, g := range items {
		status := statusNames[g.Status]
		if status == "" {
			status = "Needs evidence"
		}
		if report.Guidance[index].Bindings != report.Bindings {
			status = "Needs evidence (stale)"
		}
		if guidanceReview(g.Review) == "human" {
			status = "Owner review needed"
		}
		title := g.ID
		if label := labels["ORG-G-"+g.ID]; label != "" {
			title = label + " · " + g.ID
		}
		fmt.Fprintf(&section, "<h3 data-finding-id=\"%s\">%s</h3><p>%s</p><p>Review: %s — %s</p>", html.EscapeString("ORG-G-"+g.ID), html.EscapeString(title), reportHTMLLines(g.Text), html.EscapeString(status), reportHTMLLines(g.Reason))
		for _, e := range g.Evidence {
			fmt.Fprintf(&section, "<p><code>%s:%d</code>: %s</p>", html.EscapeString(e.Path), e.Line, html.EscapeString(e.Quote))
		}
	}
	fmt.Fprint(&section, "</section>", end)
	text := string(data)
	if a := strings.Index(text, start); a >= 0 {
		b := strings.Index(text[a:], end)
		if b < 0 {
			return errors.New("incomplete guidance HTML section")
		}
		text = text[:a] + section.String() + text[a+b+len(end):]
	} else if b := strings.LastIndex(text, "</body>"); b >= 0 {
		text = text[:b] + section.String() + text[b:]
	} else if text == "" {
		text = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Organization review</title><style>:root{color-scheme:light dark}body{font:14px system-ui;margin:24px;line-height:1.5;color:CanvasText;background:Canvas;overflow-wrap:anywhere}section{max-width:960px}code{font-size:.95em}</style></head><body>` + section.String() + "</body></html>"
	} else {
		text += section.String()
	}
	return pinned.write([]byte(text), true)
}

func WriteReportHTML(jsonPath string, value any, suppliedLabels ...map[string]string) error {
	if err := checkReportDirectory(jsonPath); err != nil {
		return err
	}
	return WriteReportHTMLAt(filepath.Dir(jsonPath), jsonPath, value, suppliedLabels...)
}

func WriteReportHTMLAt(root, jsonPath string, value any, suppliedLabels ...map[string]string) error {
	names := map[string]string{"otel-audit.json": "otel.html", "otel-instrumentation.json": "otel-instrumentation.html", "otel-verify.json": "otel-verify.html"}
	name, ok := names[filepath.Base(jsonPath)]
	if !ok {
		return nil
	}
	labels, err := reportFindingLabels(root, jsonPath, suppliedLabels)
	if err != nil {
		return err
	}
	path := filepath.Join(filepath.Dir(jsonPath), name)
	pinned, err := openReportPath(path, true, root)
	if err != nil {
		return err
	}
	defer pinned.directory.Close()
	existing, err := pinned.read(8 << 20)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var report struct {
		Status          string    `json:"status"`
		Reason          string    `json:"reason"`
		Bindings        Bindings  `json:"bindings"`
		CurrentBindings *Bindings `json:"currentBindings,omitempty"`
		RulesHash       string    `json:"rulesHash"`
		CodeHash        string    `json:"codeHash"`
		Findings        []struct {
			ID                 string          `json:"id"`
			RuleID             string          `json:"ruleId"`
			Target             Target          `json:"target"`
			Case               string          `json:"case"`
			Gap                string          `json:"gap"`
			Status             string          `json:"status"`
			Selected           bool            `json:"selected"`
			Existing           json.RawMessage `json:"existingInstrumentation"`
			VerificationStatus string          `json:"verificationStatus"`
			VerificationReason string          `json:"verificationReason"`
			CodeChanges        []string        `json:"codeChanges"`
			RemainingGaps      []string        `json:"remainingGaps"`
		} `json:"findings"`
		Checks             []RequiredCheck `json:"checks"`
		NotApplicableRules []string        `json:"notApplicableRules"`
	}
	if err := json.Unmarshal(encoded, &report); err != nil {
		return err
	}
	const start = "<!-- obstudio-organization-rules:start -->"
	const end = "<!-- obstudio-organization-rules:end -->"
	escape := html.EscapeString
	var section strings.Builder
	fmt.Fprint(&section, start, `<section aria-labelledby="organization-rules-title"><h2 id="organization-rules-title">Organization-specific rules</h2>`)
	if report.Status != "" {
		fmt.Fprintf(&section, "<p>Status: <strong>%s</strong> %s</p>", escape(report.Status), escape(report.Reason))
	}
	if report.RulesHash != "" {
		report.Bindings.Rules = report.RulesHash
	}
	if report.CodeHash != "" {
		report.Bindings.Code = report.CodeHash
	}
	fmt.Fprintf(&section, "<p>Rules: <code>%s</code><br>Code: <code>%s</code></p>", escape(report.Bindings.Rules), escape(report.Bindings.Code))
	fmt.Fprintf(&section, `<p><a href="%s">Full report and typed telemetry evidence (JSON)</a></p>`, escape(filepath.Base(jsonPath)))
	fmt.Fprint(&section, `<div style="overflow-x:auto"><table><thead><tr><th>Rule / finding</th><th>Application or route / code</th><th>Case</th><th>Result and remaining work</th></tr></thead><tbody>`)
	row := func(rule, id string, target Target, testCase, status, reason string) {
		fmt.Fprintf(&section, "<tr data-finding-id=\"%s\"><td>%s<br><code>%s</code></td><td>%s %s %s<br>%s</td><td>%s</td><td><strong>%s</strong><br>%s</td></tr>", escape(id), escape(rule), escape(reportFindingLabel(labels, id)), escape(target.Service), escape(target.Method), escape(target.Route), escape(strings.Join(target.Code, ", ")), escape(testCase), escape(status), reportHTMLLines(reason))
	}
	if len(report.Findings) > 0 {
		for _, finding := range report.Findings {
			status := finding.Status
			reason := finding.Gap
			if finding.VerificationStatus != "" {
				status = finding.VerificationStatus
				reason = finding.VerificationReason + "\n" + strings.Join(finding.RemainingGaps, "; ")
			}
			if finding.Selected {
				reason += "\nPreselected for instrumentation."
			}
			if len(finding.CodeChanges) > 0 {
				reason += "\nChanges: " + strings.Join(finding.CodeChanges, "; ")
			}
			if len(finding.Existing) > 0 {
				reason += "\nExisting instrumentation: " + string(finding.Existing)
			}
			row(finding.RuleID, finding.ID, finding.Target, finding.Case, status, reason)
		}
	} else {
		current := report.Bindings
		if report.CurrentBindings != nil {
			current = *report.CurrentBindings
		}
		for _, check := range report.Checks {
			status, reason := check.result(current)
			row(check.Rule.ID, check.FindingID, check.Target, check.Case, status, reason)
		}
	}
	if report.CurrentBindings == nil || *report.CurrentBindings == report.Bindings {
		for _, id := range report.NotApplicableRules {
			row(id, "", Target{}, "", "Not applicable", NoMatchingRouteReason)
		}
	}
	fmt.Fprint(&section, "</tbody></table></div></section>", end)
	text := string(existing)
	first, last := strings.Index(text, start), strings.Index(text, end)
	if first >= 0 && last >= first {
		text = text[:first] + section.String() + text[last+len(end):]
	} else if first >= 0 || last >= 0 {
		return errors.New("existing organization report section is malformed")
	} else if at := lastHTMLBodyEnd(text); at >= 0 {
		text = text[:at] + section.String() + text[at:]
	} else if len(existing) > 0 {
		text += "\n" + section.String()
	} else {
		text = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Organization-specific rules</title><style>body{font:14px system-ui;margin:24px;line-height:1.5}td,th{padding:8px;text-align:left;border:1px solid #aaa;vertical-align:top;white-space:pre-wrap}table{border-collapse:collapse;width:100%}code{overflow-wrap:anywhere}</style></head><body>` + section.String() + "</body></html>"
	}
	if name == "otel-instrumentation.html" {
		text = organizationInstrumentationHeading(text, report.Status)
	}
	return pinned.write([]byte(text), true)
}

func organizationInstrumentationHeading(text, status string) string {
	tokenizer := xhtml.NewTokenizer(strings.NewReader(text))
	offset, contentStart, tagStart := 0, -1, -1
	original, startTag := "", ""
	for {
		kind := tokenizer.Next()
		raw := string(tokenizer.Raw())
		start := offset
		offset += len(raw)
		if kind == xhtml.ErrorToken {
			return text
		}
		if kind == xhtml.StartTagToken {
			token := tokenizer.Token()
			if token.Data != "h2" {
				continue
			}
			selected := false
			for _, attr := range token.Attr {
				if attr.Key == "id" && attr.Val == "instrumentation-status-heading" {
					selected = true
				}
				if attr.Key == "data-ordinary-heading" {
					original = attr.Val
				}
			}
			if selected {
				tagStart, contentStart, startTag = start, offset, raw
			}
		}
		if contentStart >= 0 && kind == xhtml.EndTagToken && tokenizer.Token().Data == "h2" {
			if original == "" {
				original = html.UnescapeString(text[contentStart:start])
				startTag = strings.TrimSuffix(startTag, ">") + ` data-ordinary-heading="` + html.EscapeString(original) + `">`
			}
			heading := original
			if status == "FAIL" {
				heading = "Instrumentation and verification incomplete — organization checks failed"
			} else if status != "PASS" && status != "REVIEWED" {
				heading = "Instrumentation and verification incomplete — organization checks unfinished"
			}
			return text[:tagStart] + startTag + html.EscapeString(heading) + text[start:]
		}
	}
}

func writeHTMLAtomically(path, text string) error {
	report, err := openReportPath(path, true)
	if err != nil {
		return err
	}
	defer report.directory.Close()
	return report.write([]byte(text), true)
}

func reportHTMLLines(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>")
}

func lastHTMLBodyEnd(text string) int {
	const closing = "</body>"
	for at := len(text) - len(closing); at >= 0; at-- {
		if text[at] == '<' && strings.EqualFold(text[at:at+len(closing)], closing) {
			return at
		}
	}
	return -1
}
