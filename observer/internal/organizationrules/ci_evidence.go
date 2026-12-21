package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sort"
	"time"
)

type EvidenceFile struct {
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

const InstrumentationPath = ".observe/otel-instrumentation.json"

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
	Issues           []CIIssue                 `json:"issues"`
	Reviews          []GuidanceAssessment      `json:"reviews,omitempty"`
}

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

// MatchesApprovedRule verifies the rule applied by the report and its latest attempt.
func (check RequiredCheck) MatchesApprovedRule(approved Rule) bool {
	matches := func(observed Rule) bool {
		expected, expectedErr := json.Marshal(approved)
		actual, actualErr := json.Marshal(observed)
		return expectedErr == nil && actualErr == nil && bytes.Equal(expected, actual)
	}
	if !matches(check.Rule) {
		return false
	}
	if len(check.Attempts) == 0 {
		return true
	}
	attempt := check.Attempts[len(check.Attempts)-1].Rule
	return reflect.DeepEqual(attempt, Rule{}) || matches(attempt)
}
