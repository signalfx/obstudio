package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeObserveFile(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".observe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".observe", name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func artifactsByName(files []ArtifactFile) map[string]ArtifactFile {
	byName := make(map[string]ArtifactFile, len(files))
	for _, file := range files {
		byName[file.Name] = file
	}

	return byName
}

func TestReadSkillArtifactsReportsEachFileInWorkflowOrder(t *testing.T) {
	root := writeAudit(t, coveredAudit)
	writeObserveFile(t, root, "otel-verify.json", `{"kind":"otel-verify","meta":{"result":"Pass"}}`)
	writeObserveFile(t, root, "dashboards.preview.json", `{"schemaVersion":1,`)

	files := NewResolver(Config{WorkspaceRoot: root}).ReadSkillArtifacts()

	var names []string
	for _, file := range files {
		names = append(names, file.Name)
	}
	if got, want := strings.Join(names, ","), "otel-audit.json,otel-instrumentation.json,otel-verify.json,dashboards.preview.json"; got != want {
		t.Fatalf("artifact order = %s, want %s", got, want)
	}

	byName := artifactsByName(files)
	auditFile := byName["otel-audit.json"]
	if auditFile.Status != ArtifactOK || auditFile.Skill != "otel-audit" || auditFile.ModifiedAt == "" || auditFile.Size == 0 {
		t.Fatalf("audit artifact = %+v, want ok with metadata", auditFile)
	}
	var decoded struct {
		Meta struct {
			ServiceName string `json:"service_name"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(auditFile.Content, &decoded); err != nil || decoded.Meta.ServiceName != "checkout" {
		t.Fatalf("audit content = %s (%v), want the audit JSON", auditFile.Content, err)
	}

	if got := byName["otel-instrumentation.json"]; got.Status != ArtifactMissing || got.Content != nil || !strings.Contains(got.Message, "$otel-instrument") {
		t.Fatalf("missing instrumentation = %+v, want missing naming its skill", got)
	}
	if got := byName["otel-verify.json"]; got.Status != ArtifactOK {
		t.Fatalf("verify artifact = %+v, want ok", got)
	}
	if got := byName["dashboards.preview.json"]; got.Status != ArtifactInvalid || got.Content != nil || !strings.Contains(got.Message, "$splunk-dashboard") {
		t.Fatalf("invalid preview = %+v, want invalid with no content", got)
	}
}

func TestReadSkillArtifactsDescribesOversizedFileWithoutContent(t *testing.T) {
	root := writeAudit(t, coveredAudit)
	writeObserveFile(t, root, "otel-verify.json", `{"pad":"`+strings.Repeat("x", maxArtifactViewBytes)+`"}`)

	got := artifactsByName(NewResolver(Config{WorkspaceRoot: root}).ReadSkillArtifacts())["otel-verify.json"]
	if got.Status != ArtifactTooLarge || got.Content != nil || got.Size <= maxArtifactViewBytes {
		t.Fatalf("oversized verify = status %s, size %d, content %d bytes; want too_large with size and no content", got.Status, got.Size, len(got.Content))
	}
}

// The artifacts share the audit's containment: neither a symlink leaving the
// workspace nor a directory in place of a file is read.
func TestReadSkillArtifactsRefusesEscapesAndNonFiles(t *testing.T) {
	root := writeAudit(t, coveredAudit)
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"secret":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".observe", "otel-verify.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".observe", "otel-instrumentation.json"), 0o755); err != nil {
		t.Fatal(err)
	}

	byName := artifactsByName(NewResolver(Config{WorkspaceRoot: root}).ReadSkillArtifacts())
	for _, name := range []string{"otel-verify.json", "otel-instrumentation.json"} {
		if got := byName[name]; got.Status != ArtifactMissing || got.Content != nil || got.ModifiedAt != "" {
			t.Fatalf("%s = %+v, want missing with nothing read", name, got)
		}
	}
}

// An audit override moves the artifacts with it, like the report siblings.
func TestReadSkillArtifactsFollowsTheAuditOverride(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "svc", ".observe")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"otel-audit.json", "otel-verify.json"} {
		if err := os.WriteFile(filepath.Join(nested, name), []byte(coveredAudit), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r := NewResolver(Config{WorkspaceRoot: root, ReportPath: filepath.Join("svc", ".observe", "otel-audit.json")})
	if got := artifactsByName(r.ReadSkillArtifacts())["otel-verify.json"]; got.Status != ArtifactOK {
		t.Fatalf("verify next to the overridden audit = %+v, want ok", got)
	}
}
