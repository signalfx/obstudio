package organizationrules

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"sort"
	"time"
)

type EvidenceFile struct {
	Mode   string `json:"mode,omitempty"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// EvidenceSource hashes sorted source paths and contents. File permissions
// are excluded, as are reports; rules use rulesHash.
func EvidenceSource(ctx context.Context, directory string) ([]EvidenceFile, string, error) {
	return evidenceSource(ctx, directory, nil)
}

type sourceDigest struct {
	info    os.FileInfo
	changed time.Time
	hash    string
}

// A verification run can reuse a digest after checking file identity and both
// timestamps. The inventory and symlink resolution are refreshed on each pass.
type sourceDigests map[string]sourceDigest

func (digests sourceDigests) read(root *os.Root, name string, info os.FileInfo) (string, error) {
	var changed time.Time
	if digests != nil {
		changed = sourceChangeTime(root, name, info)
		if previous, ok := digests[name]; ok && !changed.IsZero() && changed.Equal(previous.changed) &&
			info.Size() == previous.info.Size() && info.ModTime().Equal(previous.info.ModTime()) && os.SameFile(info, previous.info) {
			return previous.hash, nil
		}
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return "", err
	}
	hash := Digest(data)
	if !changed.IsZero() {
		digests[name] = sourceDigest{info: info, changed: changed, hash: hash}
	}
	return hash, nil
}

func evidenceSource(ctx context.Context, directory string, digests sourceDigests) ([]EvidenceFile, string, error) {
	names, err := SourceFiles(ctx, directory)
	if err != nil {
		return nil, "", err
	}
	sort.Strings(names)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	files := []EvidenceFile{}
	seen := map[string]bool{}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		if name == "" || excludedSourcePath(name) || seen[name] {
			continue
		}
		seen[name] = true
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		entry := EvidenceFile{Path: name}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := root.Readlink(name)
			if err != nil {
				return nil, "", err
			}
			hash, err := digestLinkedSource(root, name, digests)
			if err != nil {
				return nil, "", fmt.Errorf("source link %s: %w", name, err)
			}
			entry.SHA256 = Digest([]byte(link + "\x00" + hash))
		} else {
			resolved, excluded, err := SourceFileInfo(root, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, "", err
			}
			if excluded {
				continue
			}
			if !info.Mode().IsRegular() || info.Size() > 64<<20 {
				return nil, "", fmt.Errorf("source %s must be a regular file of at most 64 MiB", name)
			}
			entry.SHA256, err = digests.read(root, name, resolved)
			if err != nil {
				return nil, "", err
			}
		}
		files = append(files, entry)
		if len(files) > 100000 {
			return nil, "", errors.New("source inventory exceeds 100000 files")
		}
	}
	data, err := json.Marshal(files)
	return files, Digest(data), err
}

const (
	EvidencePath        = ".observe/organization-rules-evidence.json"
	InstrumentationPath = ".observe/otel-instrumentation.json"
	EvidenceVersion     = "obstudio.evidence/v2"
	maxEvidenceBytes    = 8 << 20
)

type SubmittedEvidence struct {
	APIVersion     string         `json:"apiVersion"`
	CodeHash       string         `json:"codeHash"`
	ReportCodeHash string         `json:"reportCodeHash,omitempty"`
	RulesHash      string         `json:"rulesHash"`
	RulesVersion   string         `json:"rulesVersion"`
	Files          []EvidenceFile `json:"files"`
}

type CIIssue struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Path     string `json:"path,omitempty"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

type CIGateReport struct {
	RulesSource      *RulesSource              `json:"rulesSource,omitempty"`
	SourceAssessment *CISkillExecution         `json:"sourceAssessment,omitempty"`
	Skills           []CISkillExecution        `json:"skills,omitempty"`
	Mode             string                    `json:"mode"`
	ReviewAgent      string                    `json:"reviewAgent,omitempty"`
	Status           string                    `json:"status"`
	Revision         string                    `json:"revision"`
	RulesHash        string                    `json:"rulesHash"`
	RulesVersion     string                    `json:"rulesVersion"`
	CodeHash         string                    `json:"codeHash,omitempty"`
	Bindings         *Bindings                 `json:"bindings,omitempty"`
	Instrumentation  *CIInstrumentationSummary `json:"instrumentation,omitempty"`
	Runtime          *CIRuntimeSummary         `json:"runtime,omitempty"`
	Submitted        []CIRuntimeCheck          `json:"submittedChecks,omitempty"`
	Issues           []CIIssue                 `json:"issues"`
	Reviews          []GuidanceAssessment      `json:"reviews,omitempty"`
}

func evidenceContentHash(files []EvidenceFile) string {
	content := make([]EvidenceFile, len(files))
	for i, file := range files {
		content[i] = EvidenceFile{Path: file.Path, SHA256: file.SHA256}
	}
	data, _ := json.Marshal(content)
	return Digest(data)
}

func readEvidenceFile(directory, name string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, part := range []string{".observe", name} {
		info, err := root.Lstat(part)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("submitted evidence must not use symlinks")
		}
		if part == name && (!info.Mode().IsRegular() || info.Size() > maxEvidenceBytes) {
			return nil, errors.New("submitted evidence must be a regular file of at most 8 MiB")
		}
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxEvidenceBytes+1))
	if len(data) > maxEvidenceBytes {
		return nil, errors.New("submitted evidence exceeds 8 MiB")
	}
	return data, err
}

// SameTargets compares audited application and route identities, excluding citations.
func (a Inventory) SameTargets(b Inventory) bool {
	identities := func(targets []Target) []string {
		result := make([]string, 0, len(targets))
		for _, target := range targets {
			target.Code = nil
			data, _ := json.Marshal(target)
			result = append(result, string(data))
		}
		sort.Strings(result)
		return result
	}
	return slices.Equal(identities(a.Applications), identities(b.Applications)) && slices.Equal(identities(a.Routes), identities(b.Routes))
}

// MatchesAuditedTarget checks the route identity independently of its local ID.
func (check RequiredCheck) MatchesAuditedTarget(target Target) bool {
	matches := func(reported Target) bool {
		return reported.ID == target.ID && reported.ServiceID == target.ServiceID && reported.Service == target.Service &&
			reported.Method == target.Method && reported.Route == target.Route
	}
	if !matches(check.Target) {
		return false
	}
	if len(check.Attempts) != 0 {
		last := check.Attempts[len(check.Attempts)-1].Target
		return last.ID == "" || matches(last)
	}
	return true
}

func submittedBindingsCurrent(report Verification, code, rules string) bool {
	return report.Bindings.Code == code && report.Bindings.Rules == rules &&
		(report.CurrentBindings == nil || *report.CurrentBindings == report.Bindings)
}

func submittedRuleMatches(approved, observed Rule) bool {
	expected, expectedErr := json.Marshal(approved)
	actual, actualErr := json.Marshal(observed)
	return expectedErr == nil && actualErr == nil && bytes.Equal(expected, actual)
}

func submittedReport(ctx context.Context, directory string, data []byte, file *File, reportCode string) ([]string, error) {
	var document struct {
		Rules    Verification   `json:"organization_rules"`
		Guidance GuidanceReport `json:"organization_guidance"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, errors.New("instrumentation report is invalid JSON")
	}
	r := document.Rules
	if !submittedBindingsCurrent(r, reportCode, file.Hash) {
		return nil, errors.New("instrumentation results describe different source or rules; rerun instrumentation")
	}
	if r.Status != "PASS" && r.Status != "REVIEWED" {
		return nil, errors.New("instrumentation results are missing or unfinished")
	}
	type reportedCheck struct{ rule, target, testCase string }
	cases := map[reportedCheck]RequiredCheck{}
	reportedRules := map[string]bool{}
	approvedRules := map[string]Rule{}
	applicationTargets, routeTargets := map[string]bool{}, map[string]bool{}
	for _, rule := range file.Rules {
		approvedRules[rule.ID] = rule
	}
	for _, check := range r.Checks {
		if len(check.Attempts) == 0 {
			return nil, fmt.Errorf("rule %s has no completed result", check.Rule.ID)
		}
		last := check.Attempts[len(check.Attempts)-1]
		if last.Status != "PASS" || last.Bindings.Code != reportCode || last.Bindings.Rules != file.Hash {
			return nil, fmt.Errorf("rule %s has an unfinished or stale result", check.Rule.ID)
		}
		rule, approved := approvedRules[check.Rule.ID]
		if !approved {
			continue
		}
		if !submittedRuleMatches(rule, check.Rule) ||
			(!reflect.DeepEqual(last.Rule, Rule{}) && !submittedRuleMatches(rule, last.Rule)) {
			return nil, fmt.Errorf("instrumentation results describe a different definition for rule %s; rerun verification", rule.ID)
		}
		reportedRules[rule.ID] = true
		if rule.appliesToRoutes() {
			routeTargets[check.Target.ID] = true
		} else {
			applicationTargets[check.Target.ID] = true
		}
		cases[reportedCheck{rule.ID, check.Target.ID, check.Case}] = check
	}
	if slices.ContainsFunc(file.Rules, func(rule Rule) bool { return rule.RouteFilter != nil }) {
		raw, err := readEvidenceFile(directory, ".observe/otel-audit.json")
		if err != nil {
			return nil, fmt.Errorf("route-filtered rules require the current source audit: %w", err)
		}
		type sourceReview struct {
			CodeHash  string `json:"codeHash"`
			RulesHash string `json:"rulesHash"`
		}
		var audit struct {
			Inventory Inventory `json:"inventory"`
			Rules     struct {
				Version       int           `json:"version"`
				CodeHash      string        `json:"codeHash"`
				RulesHash     string        `json:"rulesHash"`
				SourceReview  *sourceReview `json:"sourceReview"`
				CurrentSource *struct {
					Inventory    Inventory     `json:"inventory"`
					SourceReview *sourceReview `json:"sourceReview"`
				} `json:"currentSource"`
			} `json:"organization_rules"`
		}
		if err := json.Unmarshal(raw, &audit); err != nil {
			return nil, errors.New("source audit is invalid JSON")
		}
		inventory := audit.Inventory
		if current := audit.Rules.CurrentSource; current != nil {
			baseline := sourceReview{CodeHash: inventory.CodeHash, RulesHash: file.Hash}
			fresh := sourceReview{CodeHash: reportCode, RulesHash: file.Hash}
			if audit.Rules.Version < 2 || audit.Rules.CodeHash != baseline.CodeHash || audit.Rules.RulesHash != baseline.RulesHash || audit.Rules.SourceReview == nil ||
				*audit.Rules.SourceReview != baseline || current.SourceReview == nil || *current.SourceReview != fresh ||
				!inventory.SameTargets(current.Inventory) {
				return nil, errors.New("current source audit disagrees with the baseline or approved inputs; create a fresh audit")
			}
			inventory = current.Inventory
		}
		plan := Plan(file, inventory, Bindings{Code: reportCode, Rules: file.Hash})
		reportedSkips := slices.Clone(r.NotApplicableRules)
		slices.Sort(reportedSkips)
		slices.Sort(plan.NotApplicableRules)
		if !slices.Equal(plan.NotApplicableRules, reportedSkips) {
			return nil, errors.New("submitted route applicability disagrees with the complete current audit")
		}
		for _, check := range plan.Checks {
			if check.Blocked != "" {
				return nil, fmt.Errorf("rule %s: %s", check.Rule.ID, check.Blocked)
			}
			reported, ok := cases[reportedCheck{check.Rule.ID, check.Target.ID, check.Case}]
			if !ok {
				return nil, fmt.Errorf("instrumentation results are missing required test case %s for rule %s on target %s", check.Case, check.Rule.ID, check.Target.ID)
			}
			if !reported.MatchesAuditedTarget(check.Target) {
				return nil, fmt.Errorf("instrumentation results for rule %s use an earlier identity for target %s", check.Rule.ID, check.Target.ID)
			}
		}
	} else {
		// Basic CI uses only targets reported under approved rules. It applies
		// every rule in that scope to each target the report already identifies.
		applications := slices.Sorted(maps.Keys(applicationTargets))
		routes := slices.Sorted(maps.Keys(routeTargets))
		for _, rule := range file.Rules {
			if !reportedRules[rule.ID] {
				return nil, fmt.Errorf("instrumentation results are missing rule %s", rule.ID)
			}
			targets := applications
			if rule.appliesToRoutes() {
				targets = routes
			}
			for _, target := range targets {
				for _, testCase := range rule.Cases {
					if _, ok := cases[reportedCheck{rule.ID, target, testCase}]; !ok {
						if target == "" {
							return nil, fmt.Errorf("instrumentation results are missing required test case %s for rule %s; rerun verification", testCase, rule.ID)
						}
						return nil, fmt.Errorf("instrumentation results are missing required test case %s for rule %s on target %s; rerun verification", testCase, rule.ID, target)
					}
				}
			}
		}
		if len(r.NotApplicableRules) != 0 {
			return nil, errors.New("only optional route rules can be marked not applicable")
		}
	}
	seen := map[string]bool{}
	for _, g := range document.Guidance.Guidance {
		if g.Bindings.Code != reportCode || g.Bindings.Rules != file.Hash || (g.Status != "agent_reviewed" && g.Status != "not_applicable") {
			return nil, fmt.Errorf("written rule %s has an unfinished or stale result", g.ID)
		}
		seen[g.ID] = true
	}
	indices := map[string]int{}
	for _, g := range file.Guidance {
		if !seen[g.ID] {
			return nil, fmt.Errorf("instrumentation results are missing written rule %s", g.ID)
		}
		if guidanceReview(g.Review) == "human" {
			return nil, fmt.Errorf("written rule %s requires owner approval", g.ID)
		}
		indices[g.ID] = len(indices)
	}
	if len(indices) > 0 {
		reviews := []guidanceDecision{}
		for _, g := range document.Guidance.Guidance {
			reviews = append(reviews, guidanceDecision{ID: g.ID, Status: g.Status, Reason: g.Reason, Evidence: g.Evidence})
		}
		output, _ := json.Marshal(map[string]any{"reviews": reviews})
		files, err := guidanceCitationSource(ctx, directory, output)
		if err != nil {
			return nil, fmt.Errorf("written rule source evidence: %w", err)
		}
		if _, err := decodeGuidanceReview(output, indices, files); err != nil {
			return nil, fmt.Errorf("written rule source evidence: %w", err)
		}
	}
	return r.NotApplicableRules, nil
}

func CreateEvidence(ctx context.Context, directory string, file *File) (SubmittedEvidence, error) {
	var result SubmittedEvidence
	files, code, err := EvidenceSource(ctx, directory)
	if err != nil {
		return result, err
	}
	_, _, err = CodeIdentity(ctx, directory)
	if err != nil {
		return result, err
	}
	data, err := readEvidenceFile(directory, InstrumentationPath)
	if err != nil {
		return result, fmt.Errorf("read instrumentation results: %w", err)
	}
	if _, err := submittedReport(ctx, directory, data, file, code); err != nil {
		return result, err
	}
	_, after, err := EvidenceSource(ctx, directory)
	if err != nil || code != after {
		return result, errors.New("source changed while creating evidence")
	}
	return SubmittedEvidence{APIVersion: EvidenceVersion, CodeHash: code, RulesHash: file.Hash, RulesVersion: file.APIVersion, Files: files}, nil
}

func CheckEvidence(ctx context.Context, directory, revision string, file *File) CIGateReport {
	report := CIGateReport{Mode: "basic", Status: "PASS", Revision: revision, RulesHash: file.Hash, RulesVersion: file.APIVersion, Issues: []CIIssue{}}
	issue := func(code, message, path, expected, actual string) {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, CIIssue{code, message, path, expected, actual})
	}
	commit, err := sourceAdapter(ctx).Revision(ctx, directory)
	if err != nil {
		issue("source_unavailable", "Cannot read the current source revision", "", "", "")
		return report
	}
	if commit == "" || commit != revision {
		issue("revision_mismatch", "Current checkout does not match the requested source revision", "", revision, commit)
		return report
	}
	files, code, err := EvidenceSource(ctx, directory)
	if err != nil {
		issue("source_unavailable", "Cannot checksum current source: "+err.Error(), "", "", "")
		return report
	}
	report.CodeHash = code
	data, err := readEvidenceFile(directory, EvidencePath)
	if err != nil {
		issue("evidence_missing", "Submit .observe results and run obstudio rules evidence create: "+err.Error(), EvidencePath, "", "")
		return report
	}
	var wire struct {
		SubmittedEvidence
		LegacyReportHash json.RawMessage `json:"reportHash"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil || decoder.Decode(new(any)) != io.EOF || (wire.APIVersion != EvidenceVersion && wire.APIVersion != "obstudio.evidence/v1") {
		issue("evidence_invalid", "Evidence file has an invalid format or unsupported version", EvidencePath, EvidenceVersion, wire.APIVersion)
		return report
	}
	evidence := wire.SubmittedEvidence
	if evidence.APIVersion == EvidenceVersion && evidence.ReportCodeHash != "" {
		issue("evidence_invalid", "Current evidence uses codeHash for both source and instrumentation results; regenerate evidence", EvidencePath, "", "")
		return report
	}
	hashes := []string{evidence.CodeHash, evidence.RulesHash}
	if evidence.ReportCodeHash != "" {
		hashes = append(hashes, evidence.ReportCodeHash)
	}
	for _, hash := range hashes {
		decoded, err := hex.DecodeString(hash)
		if err != nil || len(decoded) != 32 {
			issue("evidence_invalid", "Evidence contains a missing or invalid SHA-256 checksum", EvidencePath, "", "")
			return report
		}
	}
	if evidence.RulesVersion != file.APIVersion {
		issue("rules_version_mismatch", "Results use a different rules format version", EvidencePath, file.APIVersion, evidence.RulesVersion)
	}
	if evidence.RulesHash != file.Hash {
		issue("rules_mismatch", "Results use different rules from the approved repository version", EvidencePath, file.Hash, evidence.RulesHash)
	}
	encoded, _ := json.Marshal(evidence.Files)
	recordedCode := evidenceContentHash(evidence.Files)
	legacyCodeMatches := evidence.APIVersion == "obstudio.evidence/v1" && evidence.CodeHash == Digest(encoded)
	if evidence.CodeHash != recordedCode && !legacyCodeMatches {
		issue("evidence_invalid", "Recorded source file list does not match its checksum", EvidencePath, evidence.CodeHash, Digest(encoded))
	}
	if recordedCode != code {
		issue("source_mismatch", "Source changed after instrumentation; regenerate .observe results", EvidencePath, recordedCode, code)
		prior := map[string]EvidenceFile{}
		for _, f := range evidence.Files {
			prior[f.Path] = f
		}
		for _, f := range files {
			if old, ok := prior[f.Path]; !ok || old.SHA256 != f.SHA256 {
				issue("source_file_changed", "Source file was added or changed", f.Path, old.SHA256, f.SHA256)
			}
			delete(prior, f.Path)
		}
		deleted := []string{}
		for path := range prior {
			deleted = append(deleted, path)
		}
		sort.Strings(deleted)
		for _, path := range deleted {
			issue("source_file_deleted", "Source file was removed", path, prior[path].SHA256, "")
		}
	}
	data, err = readEvidenceFile(directory, InstrumentationPath)
	if err != nil {
		issue("report_missing", "Instrumentation report is missing or unsafe: "+err.Error(), InstrumentationPath, "", "")
		return report
	}
	reportCode := evidence.CodeHash
	if evidence.ReportCodeHash != "" {
		reportCode = evidence.ReportCodeHash
	}
	skipped, err := submittedReport(ctx, directory, data, file, reportCode)
	if err != nil {
		if len(report.Issues) == 0 {
			report.Submitted = submittedProblems(data, file, reportCode)
		}
		issue("report_invalid", err.Error(), InstrumentationPath, "", "")
	} else if len(report.Issues) == 0 {
		for _, id := range skipped {
			report.Submitted = append(report.Submitted, CIRuntimeCheck{RuleID: id, Status: "NOT_APPLICABLE", Reason: NoMatchingRouteReason})
		}
	}
	return report
}

// Submitted results explain a rejection. They never substitute for a fresh
// capture. Show these diagnostics only for evidence bound to current inputs.
func submittedProblems(data []byte, file *File, code string) []CIRuntimeCheck {
	var document struct {
		Rules Verification `json:"organization_rules"`
	}
	if json.Unmarshal(data, &document) != nil ||
		!submittedBindingsCurrent(document.Rules, code, file.Hash) {
		return nil
	}
	approved := map[string][]string{}
	for _, rule := range file.Rules {
		approved[rule.ID] = rule.Cases
	}
	var problems []CIRuntimeCheck
	for _, check := range document.Rules.Checks {
		if !slices.Contains(approved[check.Rule.ID], check.Case) {
			continue
		}
		status, reason := check.result(document.Rules.Bindings)
		if status == "FAIL" || status == "BLOCKED" {
			problems = append(problems, CIRuntimeCheck{
				ID: check.ID, RuleID: check.Rule.ID, Target: check.Target,
				Case: check.Case, Status: status, Reason: reason,
			})
		}
	}
	return problems
}
