package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/api"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/store"
)

func TestOrganizationRulesToolHintsDescribeSideEffects(t *testing.T) {
	checked := 0
	for _, tool := range buildToolDefs(false) {
		switch tool.Name {
		case "observer_organization_rules":
			checked++
			if tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint || !tool.Annotations.OpenWorldHint {
				t.Fatal("loading rules can fetch remote data and write execution files", tool.Annotations)
			}
		case "observer_organization_rules_convert":
			checked++
			if tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint || !tool.Annotations.DestructiveHint || !tool.Annotations.OpenWorldHint {
				t.Fatal("conversion starts an agent and replaces the existing draft", tool.Annotations)
			}
		case "observer_organization_rules_validate":
			checked++
			if !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
				t.Fatal("YAML validation should remain read-only", tool.Annotations)
			}
		}
	}
	if checked != 3 {
		t.Fatalf("checked %d organization rules tools, want 3", checked)
	}
}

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
	Register(mux, s, w)
	server := httptest.NewServer(mux)
	defer server.Close()
	s.SetEndpoints(store.Endpoints{REST: server.URL})
	var setup organizationrules.Setup
	response, err := http.Get(server.URL + "/api/organization/rules/status")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(response.Body).Decode(&setup); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	readMCPHTTP := func() organizationrules.Document {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "observer_organization_rules", "arguments": map[string]any{"required": true, "expectedStudioId": setup.StudioID}}})
		response, err := http.Post(server.URL+"/mcp", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var envelope struct {
			Result toolResult `json:"result"`
		}
		if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || envelope.Result.IsError || len(envelope.Result.Content) != 1 {
			t.Fatal(envelope, err)
		}
		var doc organizationrules.Document
		if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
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
		request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules","arguments":{"required":true,"expectedStudioId":"` + setup.StudioID + `"}}}` + "\n"
		output.Write(callRulesStdio(t, s, w, request))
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
	if first.Hash != organizationrules.Digest(rules) || readStdio().Hash != first.Hash || readMCPHTTP().Hash != first.Hash {
		t.Fatal("transports did not read Studio's configured file")
	}
	updated := string(rules) + "\n# Updated in the shared YAML workspace.\n"
	body, _ := json.Marshal(map[string]string{"yaml": updated, "expectedHash": first.Hash})
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/api/organization/rules/save", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", server.URL)
	request.Header.Set("X-Obstudio-Browser-Request", "1")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal(response.Status)
	}
	if current := readStdio(); current.Hash != organizationrules.Digest([]byte(updated)) || current.Hash != readHTTP().Hash || current.Hash != readMCPHTTP().Hash || current.Path == filepath.Join(root, organizationrules.ProjectPath) || current.RulesSource == nil || current.RulesSource.Path != filepath.Join(root, organizationrules.ProjectPath) {
		t.Fatal("MCP transports did not observe the UI's saved rules")
	}
}

func TestOrganizationRulesStdioConversionKeepsUnfinishedDraft(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("OBSTUDIO_CODEX_PATH", filepath.Join(t.TempDir(), "missing-codex"))
	w := organizationrules.NewWorkspace(t.TempDir())
	var output bytes.Buffer
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules_convert","arguments":{"agent":"codex","format":"text","text":"Every application needs reviewed telemetry"}}}` + "\n"
	output.Write(callRulesStdio(t, store.New(), w, request))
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

func TestOrganizationRulesStdioRejectsInvalidConversionSelection(t *testing.T) {
	for field, want := range map[string]string{"model": "valid coding-agent model", "effort": "valid coding-agent effort"} {
		t.Run(field, func(t *testing.T) {
			w := organizationrules.NewWorkspace(t.TempDir())
			w.SetConversion(organizationrules.Conversion{YAML: "unchanged"})
			request, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "observer_organization_rules_convert", "arguments": map[string]any{"agent": "codex", field: "--invalid", "text": "Use reviewed telemetry."}}})
			output := callRulesStdio(t, store.New(), w, string(request)+"\n")
			if !strings.Contains(string(output), want) || w.Conversion().YAML != "unchanged" {
				t.Fatal(string(output))
			}
		})
	}
}

func TestOrganizationRulesMCPValidationAndRejectedURLPreserveState(t *testing.T) {
	w := organizationrules.NewWorkspace(t.TempDir())
	w.SetConversion(organizationrules.Conversion{YAML: "unchanged"})
	s := store.New()
	s.SetEndpoints(store.Endpoints{REST: "http://127.0.0.1:43210"})
	for _, valid := range []bool{true, false} {
		yaml := "not a rules file"
		if valid {
			yaml = "apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Preserve deployment identity.\n"
		}
		request, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "observer_organization_rules_validate", "arguments": map[string]any{"yaml": yaml}}})
		output := callRulesStdio(t, s, w, string(request)+"\n")
		var response struct {
			Result toolResult `json:"result"`
		}
		if err := json.Unmarshal(output, &response); err != nil || response.Result.IsError || len(response.Result.Content) != 1 {
			t.Fatal(string(output), err)
		}
		var doc organizationrules.Document
		if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &doc); err != nil || (len(doc.Diagnostics) == 0) != valid || doc.YAML != yaml {
			t.Fatal(doc, err)
		}
	}
	failed := callRulesStdio(t, s, w, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules_convert","arguments":{"agent":"codex","url":"https://example.invalid/policy","text":"Use reviewed telemetry."}}}`+"\n")
	if !strings.Contains(string(failed), `"isError":true`) || !strings.Contains(string(failed), "open Organization standards") || !strings.Contains(string(failed), `\"setup\"`) || w.Conversion().YAML != "unchanged" {
		t.Fatal(string(failed))
	}
	status := callRulesStdio(t, s, w, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"observer_status","arguments":{}}}`+"\n")
	if strings.Contains(string(status), `"isError":true`) || !strings.Contains(string(status), "43210") {
		t.Fatal("rejected conversion broke Studio status", string(status))
	}
	if doc, err := w.Read(); err != nil || doc.Exists {
		t.Fatal("validation or failed conversion changed active rules", err)
	}
}

func TestOrganizationRulesMCPCanceledConversionKeepsPriorDraft(t *testing.T) {
	t.Setenv("OBSTUDIO_CODEX_PATH", filepath.Join(t.TempDir(), "missing-codex"))
	w := organizationrules.NewWorkspace(t.TempDir())
	w.SetConversion(organizationrules.Conversion{Original: "original", YAML: "prior draft"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := jsonRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: map[string]any{"name": "observer_organization_rules_convert", "arguments": map[string]any{"agent": "codex", "text": "All services must include deployment attributes", "format": "text"}}}
	response, handled := NewDispatcher(store.New(), w).DispatchContext(ctx, request)
	result, ok := response.Result.(toolResult)
	if !handled || !ok || !result.IsError || w.Conversion().YAML != "prior draft" || w.Conversion().Original != "original" {
		t.Fatal("canceled conversion replaced the previous draft", response, w.Conversion())
	}
}

func TestOrganizationRulesSetupThroughMCP(t *testing.T) {
	w := organizationrules.NewWorkspace(t.TempDir())
	s := store.New()
	s.SetEndpoints(store.Endpoints{REST: "http://127.0.0.1:43210"})
	call := func(args string) toolResult {
		var output bytes.Buffer
		output.Write(callRulesStdio(t, s, w, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_organization_rules","arguments":`+args+`}}`+"\n"))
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

func callRulesStdio(t *testing.T, s *store.Store, w *organizationrules.Workspace, request string) []byte {
	t.Helper()
	reader, writer := io.Pipe()
	output := &channelStdioWriter{writes: make(chan []byte, 1)}
	done := make(chan struct{})
	go func() {
		RunStdio(s, reader, output, w)
		close(done)
	}()
	defer func() {
		writer.Close()
		defer reader.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("stdio did not stop after disconnect")
		}
	}()
	if _, err := io.WriteString(writer, request); err != nil {
		t.Fatal(err)
	}
	select {
	case data := <-output.writes:
		return data
	case <-time.After(5 * time.Second):
		t.Fatal("stdio request did not complete")
		return nil
	}
}
