package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/api"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/store"
)

func TestOrganizationRulesSharedByHTTPAndStdio(t *testing.T) {
	root := t.TempDir()
	w := organizationrules.NewWorkspace(root)
	rules, err := os.ReadFile("../organizationrules/testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".obstudio"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, organizationrules.ProjectPath), rules, 0600); err != nil {
		t.Fatal(err)
	}
	s := store.New()
	mux := http.NewServeMux()
	api.Register(mux, s, w)
	server := httptest.NewServer(mux)
	defer server.Close()
	readHTTP := func() organizationrules.Document {
		response, err := http.Get(server.URL + "/api/organization/rules")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var doc organizationrules.Document
		if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	readStdio := func() organizationrules.Document {
		var output bytes.Buffer
		request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules","arguments":{}}}` + "\n"
		RunStdio(s, io.NopCloser(strings.NewReader(request)), &output, w)
		var response struct {
			Result toolResult `json:"result"`
		}
		if err := json.Unmarshal(output.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Result.IsError || len(response.Result.Content) != 1 {
			t.Fatalf("%s", output.Bytes())
		}
		var doc organizationrules.Document
		if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	first := readHTTP()
	if first.Hash != organizationrules.Digest(rules) || readStdio().Hash != first.Hash {
		t.Fatal("transports did not read Studio's configured file")
	}
	updated := string(rules) + "\n# Updated in the shared YAML workspace.\n"
	body, _ := json.Marshal(map[string]string{"yaml": updated, "expectedHash": first.Hash})
	response, err := http.Post(server.URL+"/api/organization/rules/save", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal(response.Status)
	}
	if current := readStdio(); current.Hash != organizationrules.Digest([]byte(updated)) || current.Hash != readHTTP().Hash || current.Path == filepath.Join(root, organizationrules.ProjectPath) || current.RulesSource == nil || current.RulesSource.Path != filepath.Join(root, organizationrules.ProjectPath) {
		t.Fatal("stdio did not observe the UI's saved rules")
	}
}

func TestOrganizationRulesStdioConversionKeepsUnfinishedDraft(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	w := organizationrules.NewWorkspace(t.TempDir())
	var output bytes.Buffer
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules_convert","arguments":{"agent":"codex","format":"text","text":"Every application needs reviewed telemetry"}}}` + "\n"
	RunStdio(store.New(), io.NopCloser(strings.NewReader(request)), &output, w)
	var response struct {
		Result toolResult `json:"result"`
	}
	if err := json.Unmarshal(output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	var converted struct {
		Draft       organizationrules.Conversion `json:"draft"`
		Instruction string                       `json:"instruction"`
	}
	if response.Result.IsError || len(response.Result.Content) != 1 {
		t.Fatal(output.String())
	}
	if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &converted); err != nil || converted.Draft.Coverage.Completeness != "partial" {
		t.Fatal(output.String(), err)
	}
	if !strings.Contains(converted.Instruction, "Check the returned requirements and issues") {
		t.Fatal("incomplete conversion did not give a recovery action", converted.Instruction)
	}
	if result := w.Conversion(); result == nil || result.Requirements[0].Outcome != "not_processed" {
		t.Fatal("lost unfinished draft")
	}
	if doc, err := w.Read(); err != nil || doc.Exists {
		t.Fatal("conversion changed active rules", err)
	}
}

func TestOrganizationRulesStdioRejectsInvalidModelBeforeDocumentFetch(t *testing.T) {
	w := organizationrules.NewWorkspace(t.TempDir())
	w.SetConversion(organizationrules.Conversion{YAML: "unchanged"})
	var output bytes.Buffer
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules_convert","arguments":{"agent":"codex","model":"--invalid","url":"https://must-not-fetch.test"}}}` + "\n"
	RunStdio(store.New(), io.NopCloser(strings.NewReader(request)), &output, w)
	if !strings.Contains(output.String(), "valid coding-agent model") || w.Conversion().YAML != "unchanged" {
		t.Fatal(output.String())
	}
}

func TestOrganizationRulesSetupThroughMCP(t *testing.T) {
	w := organizationrules.NewWorkspace(t.TempDir())
	s := store.New()
	s.SetEndpoints(store.Endpoints{REST: "http://127.0.0.1:43210"})
	call := func(args string) toolResult {
		var output bytes.Buffer
		RunStdio(s, io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules","arguments":`+args+`}}`+"\n")), &output, w)
		var response struct {
			Result toolResult `json:"result"`
		}
		if err := json.Unmarshal(output.Bytes(), &response); err != nil {
			t.Fatal(err, output.String())
		}
		return response.Result
	}
	status := call(`{"statusOnly":true}`)
	var setup organizationrules.Setup
	if status.IsError || json.Unmarshal([]byte(status.Content[0].Text), &setup) != nil || setup.Status != "not_configured" || setup.UIURL == "" {
		t.Fatal(status)
	}
	required := call(`{"required":true,"expectedStudioId":"` + setup.StudioID + `"}`)
	if !required.IsError || !strings.Contains(required.Content[0].Text, `"setup"`) || !strings.Contains(required.Content[0].Text, "not_configured") {
		t.Fatal(required)
	}
	wrong := call(`{"required":true,"expectedStudioId":"different"}`)
	if !wrong.IsError || !strings.Contains(wrong.Content[0].Text, "studio_mismatch") {
		t.Fatal(wrong)
	}
	wrong = call(`{"statusOnly":true,"expectedStudioId":"different"}`)
	if !wrong.IsError || !strings.Contains(wrong.Content[0].Text, "studio_mismatch") {
		t.Fatal(wrong)
	}
	if call(`{}`).IsError {
		t.Fatal("ordinary missing-rule run became required")
	}
}
