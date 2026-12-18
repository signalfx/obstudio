package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/agenttest"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
	"github.com/signalfx/obstudio/observer/internal/skillpackage"
)

func TestConversionModelAPIValidationAndIsolation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test agent uses a POSIX shell")
	}
	directory := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"chosen","displayName":"Chosen"}],"secret":"PRIVATE"}}}'
/bin/cat >/dev/null
`
	if err := os.WriteFile(filepath.Join(directory, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	w := organizationrules.NewWorkspace(t.TempDir())
	w.SetConversion(organizationrules.Conversion{YAML: "existing draft"})
	mux := http.NewServeMux()
	registerOrganizationRules(mux, w)
	call := func(path, body, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rw := httptest.NewRecorder()
		mux.ServeHTTP(rw, r)
		return rw
	}
	if result := call("models", `{"agent":"codex"}`, ""); result.Code != 422 {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("models", `{"agent":"claude-code"}`, ""); result.Code != 200 || !strings.Contains(result.Body.String(), `"id":"chosen"`) || strings.Contains(result.Body.String(), "PRIVATE") {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("models", `{"agent":"claude-code"}`, "https://external.test"); result.Code != 403 {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("models", `{"agent":"claude-code","unexpected":true}`, ""); result.Code != 400 {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("convert", `{"agent":"claude-code","model":"chosen","effort":"--bad","source":{"format":"text","content":"Use reviewed telemetry"}}`, ""); result.Code != 422 || !strings.Contains(result.Body.String(), "valid coding-agent effort") {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("convert", `{"agent":"claude-code","model":"--bad","source":{"format":"text","content":"Use reviewed telemetry"}}`, ""); result.Code != 422 || !strings.Contains(result.Body.String(), "valid coding-agent model") {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("convert", `{"agent":"claude-code","url":"https://example.invalid/policy"}`, ""); result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), "unknown field") {
		t.Fatal("conversion API accepted a URL instead of source content", result.Code, result.Body)
	}
	if w.Conversion().YAML != "existing draft" {
		t.Fatal("model metadata or invalid choice replaced the draft")
	}
}

func TestOrganizationRulesCanceledConversionPreservesDraftAndRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell for the test agent")
	}
	root := t.TempDir()
	workspace := organizationrules.NewWorkspace(root)
	prior := organizationrules.Conversion{Original: "Existing draft", YAML: "existing draft bytes"}
	workspace.SetConversion(prior)
	rules := []byte("apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log secrets\n")
	if _, _, err := skillpackage.Import(root, rules); err != nil {
		t.Fatal(err)
	}
	agents := t.TempDir()
	marker := filepath.Join(agents, "started")
	t.Setenv("PATH", agents)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CONVERSION_TEST_MARKER", marker)
	if err := os.WriteFile(filepath.Join(agents, "codex"), []byte(agenttest.BlockingCodex), 0700); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	ctx, cancel := context.WithCancel(context.Background())
	body := `{"agent":"codex","source":{"name":"Policy","format":"text","content":"Never log Authorization header values"}}`
	request := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/convert", strings.NewReader(body)).WithContext(ctx)
	request.RemoteAddr = "127.0.0.1:12345"
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(httptest.NewRecorder(), request)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("cancelled conversion did not stop")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("conversion agent never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("conversion kept running after request cancellation")
	}
	if draft := workspace.Conversion(); draft == nil || draft.Original != prior.Original || draft.YAML != prior.YAML {
		t.Fatal("cancelled conversion replaced the existing draft", draft)
	}
	if doc, err := workspace.Read(); err != nil || doc.Hash != organizationrules.Digest(rules) {
		t.Fatal("cancelled conversion changed saved rules", err)
	}
}

func TestOrganizationRulesAPI(t *testing.T) {
	root := t.TempDir()
	workspace := organizationrules.NewWorkspace(root)
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	data, err := os.ReadFile("../organizationrules/testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		encoded, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules"+path, bytes.NewReader(encoded))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := call("GET", "", nil); w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"exists":false`)) {
		t.Fatal(w.Code, w.Body)
	}
	if w := call("POST", "/save", map[string]any{"yaml": string(data), "expectedHash": ""}); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := call("POST", "/save", map[string]any{"yaml": "broken", "expectedHash": organizationrules.Digest(data)}); w.Code != 422 {
		t.Fatal(w.Code, w.Body)
	}
	if doc, _ := workspace.Read(); doc.Hash != organizationrules.Digest(data) {
		t.Fatal("invalid rules replaced saved file")
	}
	if _, _, err := skillpackage.Import(root, append(data, '\n')); err != nil {
		t.Fatal(err)
	}
	if w := call("POST", "/save", map[string]any{"yaml": string(data), "expectedHash": organizationrules.Digest(data)}); w.Code != 409 {
		t.Fatal(w.Code, w.Body)
	}
	w := call("GET", "", nil)
	if w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("exposes private organization rules cross-origin")
	}
	r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/save", bytes.NewReader([]byte(`{}`)))
	r.Header.Set("Origin", "https://untrusted.example")
	r.RemoteAddr = "127.0.0.1:12345"
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code, w.Body)
	}
	for _, header := range []bool{false, true} {
		encoded, _ := json.Marshal(map[string]string{"yaml": string(data)})
		request := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/validate", bytes.NewReader(encoded))
		request.RemoteAddr = "127.0.0.1:12345"
		request.Header.Set("Origin", "http://127.0.0.1:3000")
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		if header {
			request.Header.Set("X-Obstudio-Browser-Request", "1")
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		expected := 403
		if header {
			expected = 200
		}
		if response.Code != expected {
			t.Fatal(response.Code, response.Body)
		}
	}

	const filtered = `apiVersion: obstudio.rules/v1alpha5
rules:
  - id: R1
    description: Record duration on matching POST routes.
    appliesTo: all_http_routes
    cases: [conflict_response]
    routeFilter:
      whenPresent: true
      methods: [POST]
      include: ["/orders/{id}", "/ready"]
      exclude: ["/ready"]
    check:
      type: metric.required
      name: http.server.request.duration
`
	current, err := workspace.Read()
	if err != nil {
		t.Fatal(err)
	}
	if w := call("POST", "/validate", map[string]any{"yaml": filtered}); w.Code != 200 || !strings.Contains(w.Body.String(), `"diagnostics":[]`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := call("POST", "/save", map[string]any{"yaml": filtered, "expectedHash": current.Hash}); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	w = call("GET", "", nil)
	var reloaded organizationrules.Document
	if err := json.Unmarshal(w.Body.Bytes(), &reloaded); err != nil || w.Code != 200 || reloaded.YAML != filtered {
		t.Fatalf("Studio did not round-trip the filtered rule: HTTP %d %s %v", w.Code, w.Body, err)
	}

}

func TestOrganizationRulesLocalImportSavesSourceAndRulesTogether(t *testing.T) {
	for _, mode := range []string{"select-local", "source-write-fails", "stale-hash", "local-copy", "omitted-intent"} {
		t.Run(mode, func(t *testing.T) {
			project := t.TempDir()
			original, err := os.ReadFile("../organizationrules/testdata/rules.yaml")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := skillpackage.Import(project, original); err != nil {
				t.Fatal(err)
			}
			workspace := organizationrules.NewWorkspace(project)
			if err := workspace.SetSource(organizationrules.SourceConfig{Mode: "remote", Provider: "url", URL: "https://policy.example.test/rules.yaml"}); err != nil {
				t.Fatal(err)
			}
			paths := []string{organizationrules.ProjectPath, ".obstudio/rules-origin.json", organizationrules.SourceConfigPath}
			before := map[string][]byte{}
			for _, path := range paths {
				before[path], err = os.ReadFile(filepath.Join(project, path))
				if err != nil {
					t.Fatal(err)
				}
			}
			incoming := append(append([]byte{}, original...), '\n')
			input := map[string]any{"yaml": string(incoming), "expectedHash": organizationrules.Digest(original), "selectLocal": mode != "local-copy"}
			status := http.StatusOK
			if mode == "omitted-intent" {
				delete(input, "selectLocal")
			} else if mode == "source-write-fails" {
				lock := filepath.Join(project, ".obstudio/rules-source.lock")
				if err := os.Remove(lock); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(lock, 0700); err != nil {
					t.Fatal(err)
				}
				status = http.StatusInternalServerError
			} else if mode == "stale-hash" {
				input["expectedHash"] = "stale"
				status = http.StatusConflict
			}
			mux := http.NewServeMux()
			registerOrganizationRules(mux, workspace)
			body, _ := json.Marshal(input)
			r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/save", bytes.NewReader(body))
			r.RemoteAddr = "127.0.0.1:1234"
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, r)
			if response.Code != status {
				t.Fatal(response.Code, response.Body.String())
			}
			config, err := workspace.SourceConfig()
			if err != nil || (config.Mode == "local") != (mode == "select-local") {
				t.Fatal("active source changed unexpectedly", config, err)
			}
			if status != http.StatusOK {
				for _, path := range paths {
					after, err := os.ReadFile(filepath.Join(project, path))
					if err != nil || !bytes.Equal(after, before[path]) {
						t.Fatal("failed import changed saved state", path, err)
					}
				}
				return
			}
			after, err := os.ReadFile(filepath.Join(project, organizationrules.ProjectPath))
			if err != nil || !bytes.Equal(after, incoming) {
				t.Fatal("successful save lost imported rules", err)
			}
			if mode == "select-local" {
				var result organizationrules.Document
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.SourceConfig == nil || result.SourceConfig.Mode != "local" || result.LocalHash == nil || *result.LocalHash != result.Hash || result.Path == "" || result.Setup == nil {
					t.Fatal("save response omitted the committed source", result, err)
				}
			}
		})
	}
}

func TestOrganizationRulesConversionKeepsUnfinishedDraft(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	workspace := organizationrules.NewWorkspace(t.TempDir())
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	body := `{"agent":"codex","source":{"name":"Policy","format":"text","content":"Every application needs reviewed telemetry"}}`
	r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/convert", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	var result organizationrules.Conversion
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Coverage.Completeness != "partial" || result.Requirements[0].Outcome != "not_processed" {
		t.Fatal(w.Body)
	}
	saved := workspace.Conversion()
	if saved == nil || saved.Original != result.Original || saved.Coverage.Completeness != "partial" {
		t.Fatal("partial conversion was discarded")
	}
	if doc, err := workspace.Read(); err != nil || doc.Exists {
		t.Fatal("conversion changed active rules", err)
	}
}

func TestOrganizationRulesConversionAcceptsBinaryWordUpload(t *testing.T) {
	// An unreadable Word body takes the normal conversion path before any
	// coding agent starts and must return a useful, unfinished draft.
	var file bytes.Buffer
	archive := zip.NewWriter(&file)
	xml, err := archive.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := xml.Write([]byte(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:drawing/></w:r></w:p></w:body></w:document>`)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(struct {
		Agent  string                           `json:"agent"`
		Source organizationrules.SourceDocument `json:"source"`
	}{
		Agent:  "codex",
		Source: organizationrules.SourceDocument{Name: "policy.docx", Format: "docx", Data: file.Bytes()},
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, organizationrules.NewWorkspace(t.TempDir()))
	request := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/convert", bytes.NewReader(body))
	request.RemoteAddr = "127.0.0.1:12345"
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	var result organizationrules.Conversion
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK {
		t.Fatalf("binary Word request failed: %d %s, %v", response.Code, response.Body, err)
	}
	if result.Coverage.Completeness != "partial" || result.YAML != "" || len(result.Issues) == 0 ||
		result.Issues[0].Source != "Word body block 1" {
		t.Fatalf("unreadable Word content did not produce an unfinished draft: %+v", result)
	}
}

func TestOrganizationRulesAPIStoresGuidanceInTheSameFile(t *testing.T) {
	workspace := organizationrules.NewWorkspace(t.TempDir())
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	yaml := "apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: G-PRIVACY\n    text: Never log Authorization header values\n    review: agent\n"
	body, _ := json.Marshal(map[string]string{"yaml": yaml, "expectedHash": ""})
	r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/save", bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	doc, err := workspace.Read()
	if err != nil || doc.YAML != yaml || doc.File == nil || len(doc.File.Guidance) != 1 || len(doc.File.Rules) != 0 {
		t.Fatal(doc, err)
	}
}

func TestOrganizationRulesRemoteDraftPreservesActiveSnapshot(t *testing.T) {
	root := t.TempDir()
	repo := t.TempDir()
	w := organizationrules.NewWorkspace(root)
	local := []byte("apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log Authorization values.\n")
	remote := bytes.ReplaceAll(local, []byte("Authorization"), []byte("Cookie"))
	if _, _, err := skillpackage.Import(root, local); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "approved"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	_ = os.WriteFile(filepath.Join(repo, "rules.yaml"), remote, 0600)
	for _, args := range [][]string{{"add", "rules.yaml"}, {"-c", "user.name=Rules test", "-c", "user.email=rules@localhost", "commit", "-qm", "Rules"}} {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, w)
	post := func(action string, input any) organizationrules.Document {
		raw, _ := json.Marshal(input)
		req := httptest.NewRequest("POST", "http://127.0.0.1/api/organization/rules/"+action, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Obstudio-Browser-Request", "1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", action, rec.Code, rec.Body.String())
		}
		var doc organizationrules.Document
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	selected := post("source", organizationrules.SourceConfig{Mode: "remote", Repository: repo, Branch: "approved", Path: "rules.yaml"})
	if selected.Hash != organizationrules.Digest(remote) || selected.LocalHash == nil || *selected.LocalHash != organizationrules.Digest(local) {
		t.Fatal("remote view lost local save binding", selected)
	}
	draft := bytes.ReplaceAll(local, []byte("Authorization"), []byte("request body"))
	post("save", map[string]any{"yaml": string(draft), "expectedHash": selected.LocalHash})
	status, err := w.ReadStatus()
	if err != nil || status.Hash != organizationrules.Digest(remote) || status.SourceConfig.Mode != "remote" {
		t.Fatal("saving draft changed active remote snapshot", err)
	}
	file, err := w.Read()
	if err != nil || file.Hash != organizationrules.Digest(draft) {
		t.Fatal("remote working draft not saved locally", err)
	}
	post("source", organizationrules.SourceConfig{Mode: "local"})
	status, err = w.ReadStatus()
	if err != nil || status.Hash != organizationrules.Digest(draft) {
		t.Fatal("switching local did not retain working file", err)
	}
}

func TestOrganizationRulesFailedSourceChangeKeepsPreviousSelection(t *testing.T) {
	for _, mode := range []string{"local", "remote"} {
		t.Run(mode, func(t *testing.T) {
			for _, name := range []string{"OBSTUDIO_RULES_PROVIDER", "OBSTUDIO_RULES_SERVER_URL", "OBSTUDIO_RULES_TOKEN"} {
				t.Setenv(name, "")
			}
			workspace := organizationrules.NewWorkspace(t.TempDir())
			local := []byte("apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log Authorization values.\n")
			remote := bytes.ReplaceAll(local, []byte("Authorization"), []byte("Cookie"))
			if _, _, err := skillpackage.Import(workspace.Root, local); err != nil {
				t.Fatal(err)
			}
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rules.yaml" {
					w.WriteHeader(404)
					return
				}
				_, _ = w.Write(remote)
			}))
			defer server.Close()
			previous := organizationrules.SourceConfig{Mode: mode}
			if mode == "remote" {
				previous.URL = server.URL + "/rules.yaml"
			}
			if err := workspace.SetSource(previous); err != nil {
				t.Fatal(err)
			}
			before, err := workspace.Resolve(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			registerOrganizationRules(mux, workspace)
			post := func(cfg organizationrules.SourceConfig) organizationrules.Document {
				raw, _ := json.Marshal(cfg)
				req := httptest.NewRequest("POST", "http://127.0.0.1/api/organization/rules/source", bytes.NewReader(raw))
				req.RemoteAddr = "127.0.0.1:12345"
				req.Header.Set("X-Obstudio-Browser-Request", "1")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != 200 {
					t.Fatalf("%d: %s", rec.Code, rec.Body.String())
				}
				var doc organizationrules.Document
				if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				return doc
			}
			failed := post(organizationrules.SourceConfig{Mode: "remote", URL: server.URL + "/missing.yaml"})
			current, err := workspace.SourceConfig()
			if err != nil || current != previous || failed.SourceConfig == nil || *failed.SourceConfig != previous || failed.SourceError == "" || failed.Hash != before.Hash {
				t.Fatalf("previous source was lost: %+v %v %+v", current, err, failed)
			}
			status, err := workspace.ReadStatus()
			if err != nil || status.Hash != before.Hash || status.SourceError != "" {
				t.Fatalf("previous rules were lost: %+v %v", status, err)
			}
			loaded := post(organizationrules.SourceConfig{Mode: "remote", URL: server.URL + "/rules.yaml"})
			if loaded.SourceError != "" || loaded.YAML != string(remote) || loaded.SourceConfig.Mode != "remote" {
				t.Fatal("retry did not load rules", loaded)
			}
		})
	}
}

func TestOrganizationRulesSetupRepairAndPinnedResolve(t *testing.T) {
	w := organizationrules.NewWorkspace(t.TempDir())
	raw := []byte("apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log Authorization values.\n")
	if _, _, err := skillpackage.Import(w.Root, raw); err != nil {
		t.Fatal(err)
	}
	broken := []byte("{broken settings")
	if err := os.WriteFile(w.RootPath(organizationrules.SourceConfigPath), broken, 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, w)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:43210/api/organization/rules"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("X-Obstudio-Browser-Request", "1")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	initial := call("GET", "", "")
	var doc organizationrules.Document
	if initial.Code != 200 || json.Unmarshal(initial.Body.Bytes(), &doc) != nil || doc.Setup.Status != "invalid_source" {
		t.Fatal(initial.Code, initial.Body)
	}
	server := ruletest.NewServer(t, http.NotFoundHandler())
	defer server.Close()
	cfg, _ := json.Marshal(organizationrules.SourceConfig{Mode: "remote", URL: server.URL + "/missing.yaml"})
	failed := call("POST", "/source", string(cfg))
	if failed.Code != 200 || json.Unmarshal(failed.Body.Bytes(), &doc) != nil || doc.SourceError == "" || doc.Setup.Status != "not_found_or_denied" || doc.Diagnostics == nil {
		t.Fatal(failed.Code, failed.Body)
	}
	if data, _ := os.ReadFile(w.RootPath(organizationrules.SourceConfigPath)); !bytes.Equal(data, broken) {
		t.Fatal("malformed previous settings lost after failed repair")
	}
	repaired := call("POST", "/source", `{"mode":"local"}`)
	doc = organizationrules.Document{}
	if repaired.Code != 200 || json.Unmarshal(repaired.Body.Bytes(), &doc) != nil || doc.SourceError != "" || doc.Setup.Status != "ready" {
		t.Fatal(repaired.Code, repaired.Body)
	}
	id := doc.Setup.StudioID
	wrong := call("POST", "/resolve", `{"required":true,"expectedStudioId":"wrong"}`)
	if wrong.Code != 422 || wrong.Header().Get("Content-Type") != "application/json" || !strings.Contains(wrong.Body.String(), "studio_mismatch") {
		t.Fatal(wrong.Code, wrong.Body)
	}
	resolved := call("POST", "/resolve", `{"required":true,"expectedStudioId":"`+id+`"}`)
	if resolved.Code != 200 || json.Unmarshal(resolved.Body.Bytes(), &doc) != nil || doc.Setup.Status != "ready" || doc.YAML != string(raw) {
		t.Fatal(resolved.Code, resolved.Body)
	}
	r := httptest.NewRequest("POST", "http://127.0.0.1:43210/api/organization/rules/resolve", strings.NewReader(`{}`))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Origin", "https://unrelated.example")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Fatal("cross-origin resolve allowed", rec.Code)
	}
}

func TestConfluenceSourceAPIReturnsPartialDraftWithoutActivatingIt(t *testing.T) {
	data, err := os.ReadFile("../organizationrules/testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"123","title":"Policy","version":{"number":1},"body":{"storage":{"value":"<p>Readable rules and an image</p>"}}}`))
	}))
	defer page.Close()
	workspace := organizationrules.NewWorkspace(t.TempDir())
	workspace.RemoteDocumentConverter = func(ctx context.Context, agent string, source organizationrules.SourceDocument) (organizationrules.Conversion, error) {
		if agent != "claude-code" || organizationrules.ConversionModel(ctx) != "chosen-model" || organizationrules.ConversionEffort(ctx) != "high" {
			t.Fatal("API lost model", agent, organizationrules.ConversionModel(ctx))
		}
		return organizationrules.Conversion{YAML: string(data), Original: source.Content, Status: "needs_review", Coverage: organizationrules.ConversionCoverage{Completeness: "partial", Unreadable: 1}}, nil
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	body, _ := json.Marshal(organizationrules.SourceConfig{Mode: "remote", Provider: "confluence", URL: page.URL + "/pages/123", Agent: "claude-code", Model: "chosen-model", Effort: "high"})
	request := httptest.NewRequest("POST", "http://127.0.0.1/api/organization/rules/source", bytes.NewReader(body))
	request.RemoteAddr = "127.0.0.1:12345"
	result := httptest.NewRecorder()
	mux.ServeHTTP(result, request)
	var doc organizationrules.Document
	if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &doc) != nil || doc.Conversion == nil || doc.Conversion.YAML != string(data) || doc.SourceError == "" || doc.Exists {
		t.Fatal(result.Code, result.Body)
	}
	if current, err := workspace.SourceConfig(); err != nil || current.Mode != "local" {
		t.Fatal("partial draft activated", current, err)
	}
	latest := httptest.NewRecorder()
	mux.ServeHTTP(latest, httptest.NewRequest("GET", "http://127.0.0.1/api/organization/rules/conversion", nil))
	var converted organizationrules.Conversion
	if latest.Code != 200 || json.Unmarshal(latest.Body.Bytes(), &converted) != nil || converted.YAML != string(data) || converted.Coverage.Unreadable != 1 {
		t.Fatal("source conversion diagnostics were not retained", latest.Code)
	}
}

func TestRepositoryDocumentSourceAPIRequestsConversionThenLoads(t *testing.T) {
	remote := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("# Organization standard\nNever log credentials."))
	}))
	defer remote.Close()
	workspace := organizationrules.NewWorkspace(t.TempDir())
	workspace.RemoteDocumentConverter = func(ctx context.Context, agent string, _ organizationrules.SourceDocument) (organizationrules.Conversion, error) {
		if agent != "claude-code" || organizationrules.ConversionModel(ctx) != "selected-model" {
			t.Error(agent, organizationrules.ConversionModel(ctx))
		}
		return organizationrules.Conversion{Status: "needs_review", YAML: "apiVersion: obstudio.rules/v1alpha5\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log credentials.\n", Coverage: organizationrules.ConversionCoverage{Completeness: "accounted"}}, nil
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	cfg := organizationrules.SourceConfig{Mode: "remote", Provider: "url", URL: remote.URL + "/README.md"}
	call := func() organizationrules.Document {
		t.Helper()
		body, _ := json.Marshal(cfg)
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/source", bytes.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Obstudio-Browser-Request", "1")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, r)
		var doc organizationrules.Document
		if err := json.Unmarshal(out.Body.Bytes(), &doc); err != nil || out.Code != 200 {
			t.Fatal(out.Code, out.Body, err)
		}
		return doc
	}
	first := call()
	if first.Setup.Status != "needs_conversion" || first.SourceConfig.Mode != "local" {
		t.Fatal(first)
	}
	cfg.Agent, cfg.Model = "claude-code", "selected-model"
	second := call()
	if second.SourceError != "" || second.Setup.Status != "ready" || second.SourceConfig.Agent != "claude-code" || second.RulesSource.DocumentHash == "" {
		t.Fatal(second)
	}
}
