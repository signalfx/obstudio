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
	RulesSource  *RulesSource         `json:"rulesSource,omitempty"`
	Skills       []CISkillExecution   `json:"skills,omitempty"`
	Mode         string               `json:"mode"`
	ReviewAgent  string               `json:"reviewAgent,omitempty"`
	Status       string               `json:"status"`
	Revision     string               `json:"revision"`
	RulesHash    string               `json:"rulesHash"`
	RulesVersion string               `json:"rulesVersion"`
	CodeHash     string               `json:"codeHash,omitempty"`
	Bindings     *Bindings            `json:"bindings,omitempty"`
	Runtime      *CIRuntimeSummary    `json:"runtime,omitempty"`
	Issues       []CIIssue            `json:"issues"`
	Reviews      []GuidanceAssessment `json:"reviews,omitempty"`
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

func submittedRuleMatches(approved, observed Rule) bool {
	expected, expectedErr := json.Marshal(approved)
	actual, actualErr := json.Marshal(observed)
	return expectedErr == nil && actualErr == nil && bytes.Equal(expected, actual)
}

func submittedReport(ctx context.Context, directory string, data []byte, file *File, reportCode string) error {
	var document struct {
		Rules    Verification   `json:"organization_rules"`
		Guidance GuidanceReport `json:"organization_guidance"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return errors.New("instrumentation report is invalid JSON")
	}
	r := document.Rules
	if r.Bindings.Code != reportCode || r.Bindings.Rules != file.Hash {
		return errors.New("instrumentation results describe different source or rules; rerun instrumentation")
	}
	if r.Status != "PASS" && r.Status != "REVIEWED" {
		return errors.New("instrumentation results are missing or unfinished")
	}
	type reportedCheck struct{ rule, target, testCase string }
	cases := map[reportedCheck]bool{}
	reportedRules := map[string]bool{}
	approvedRules := map[string]Rule{}
	applicationTargets, routeTargets := map[string]bool{}, map[string]bool{}
	for _, rule := range file.Rules {
		approvedRules[rule.ID] = rule
	}
	for _, check := range r.Checks {
		if len(check.Attempts) == 0 {
			return fmt.Errorf("rule %s has no completed result", check.Rule.ID)
		}
		last := check.Attempts[len(check.Attempts)-1]
		if last.Status != "PASS" || last.Bindings.Code != reportCode || last.Bindings.Rules != file.Hash {
			return fmt.Errorf("rule %s has an unfinished or stale result", check.Rule.ID)
		}
		rule, approved := approvedRules[check.Rule.ID]
		if !approved {
			continue
		}
		if !submittedRuleMatches(rule, check.Rule) ||
			(!reflect.DeepEqual(last.Rule, Rule{}) && !submittedRuleMatches(rule, last.Rule)) {
			return fmt.Errorf("instrumentation results describe a different definition for rule %s; rerun verification", rule.ID)
		}
		reportedRules[rule.ID] = true
		if rule.appliesToRoutes() {
			routeTargets[check.Target.ID] = true
		} else {
			applicationTargets[check.Target.ID] = true
		}
		cases[reportedCheck{rule.ID, check.Target.ID, check.Case}] = true
	}
	// Basic CI uses only targets reported under approved rules. It applies
	// every rule in that scope to each target the report already identifies.
	applications := slices.Sorted(maps.Keys(applicationTargets))
	routes := slices.Sorted(maps.Keys(routeTargets))
	for _, rule := range file.Rules {
		if !reportedRules[rule.ID] {
			return fmt.Errorf("instrumentation results are missing rule %s", rule.ID)
		}
		targets := applications
		if rule.appliesToRoutes() {
			targets = routes
		}
		for _, target := range targets {
			for _, testCase := range rule.Cases {
				if !cases[reportedCheck{rule.ID, target, testCase}] {
					if target == "" {
						return fmt.Errorf("instrumentation results are missing required test case %s for rule %s; rerun verification", testCase, rule.ID)
					}
					return fmt.Errorf("instrumentation results are missing required test case %s for rule %s on target %s; rerun verification", testCase, rule.ID, target)
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, g := range document.Guidance.Guidance {
		if g.Bindings.Code != reportCode || g.Bindings.Rules != file.Hash || (g.Status != "agent_reviewed" && g.Status != "not_applicable") {
			return fmt.Errorf("written rule %s has an unfinished or stale result", g.ID)
		}
		seen[g.ID] = true
	}
	indices := map[string]int{}
	for _, g := range file.Guidance {
		if !seen[g.ID] {
			return fmt.Errorf("instrumentation results are missing written rule %s", g.ID)
		}
		if guidanceReview(g.Review) == "human" {
			return fmt.Errorf("written rule %s requires owner approval", g.ID)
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
			return fmt.Errorf("written rule source evidence: %w", err)
		}
		if _, err := decodeGuidanceReview(output, indices, files); err != nil {
			return fmt.Errorf("written rule source evidence: %w", err)
		}
	}
	return nil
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
	if err := submittedReport(ctx, directory, data, file, code); err != nil {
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
	if err := submittedReport(ctx, directory, data, file, reportCode); err != nil {
		issue("report_invalid", err.Error(), InstrumentationPath, "", "")
	}
	return report
}
