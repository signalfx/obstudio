package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/signalfx/obstudio/observer/internal/agenttest"
)

func TestRulesChildEnvironmentRemovesSelectedConnectionCredentials(t *testing.T) {
	project := t.TempDir()
	storeDir := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", storeDir)
	id := strings.Repeat("a", 32)
	metadata := Connection{ID: id, Name: "CI rules", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: "private-token", TokenEnv: "SELECTED_RULES_SECRET"}
	data, _ := json.Marshal(metadata)
	if err := os.WriteFile(filepath.Join(storeDir, id+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	policy := NewWorkspace(project)
	if err := policy.SetSource(SourceConfig{Mode: "remote", URL: "https://gitlab.example.test/org/policy/-/blob/main/rules.yaml", Connection: id}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SELECTED_RULES_SECRET", "selected_rules_secret", "OBSTUDIO_RULES_TOKEN", "CI_JOB_TOKEN", "RULES_READ_TOKEN", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET"} {
		t.Setenv(name, "retrieval-only")
	}
	t.Setenv("UNRELATED_AGENT_SETTING", "preserved")
	filtered, err := rulesChildEnvironment("", os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	environment := strings.Join(filtered, "\n")
	for _, name := range []string{"SELECTED_RULES_SECRET=", "selected_rules_secret=", "OBSTUDIO_RULES_", "CI_JOB_TOKEN=", "RULES_READ_TOKEN=", "OBSTUDIO_CONFLUENCE_TOKEN=", "ATLASSIAN_CLIENT_SECRET="} {
		if strings.Contains(environment, name) {
			t.Fatalf("child environment contains %s", name)
		}
	}
	if !strings.Contains(environment, "UNRELATED_AGENT_SETTING=preserved") {
		t.Fatal("unrelated agent setting was removed")
	}
}

func TestRulesChildEnvironmentIsolatesOAuthFailuresAndBlocksUnreadableMetadata(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
	id := strings.Repeat("b", 32)
	path := filepath.Join(root, id+".json")
	if err := os.WriteFile(path, []byte(`{"tokenEnv":"CUSTOM_POLICY_KEY"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "oauth"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret", "custom_policy_key=secret", "AGENT_AUTH=preserved"})
	if err != nil || strings.Join(env, "\n") != "AGENT_AUTH=preserved" {
		t.Fatal("OAuth directory failure prevented token isolation", env, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret"}); err == nil || env != nil {
		t.Fatal("uninspectable credentials reached a child", env, err)
	}
	if _, err := auditedGoEnvironment(context.Background(), filepath.Join(root, "must-not-run")); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatal("Go command was not stopped by credential discovery", err)
	}
	workspace := t.TempDir()
	request := CISkillRequest{Skill: "otel-audit", Report: filepath.Join(workspace, "audit.json")}
	if _, err := RunCISkill(context.Background(), workspace, "codex", []string{filepath.Join(root, "must-not-run")}, request); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatal("agent was not stopped by credential discovery", err)
	}
}

func TestRulesChildEnvironmentRejectsNullConnectionMetadata(t *testing.T) {
	for _, directory := range []string{"", "oauth"} {
		t.Run(directory, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
			metadataRoot := filepath.Join(root, directory)
			if err := os.MkdirAll(metadataRoot, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(metadataRoot, strings.Repeat("a", 32)+".json")
			for _, content := range []string{"null", "[]", `"metadata"`} {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				if env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret"}); err == nil || env != nil {
					t.Fatalf("invalid metadata %s allowed a child environment: %v, %v", content, env, err)
				}
			}
			if err := os.WriteFile(path, []byte(`{"tokenEnv":"CUSTOM_POLICY_KEY"}`), 0600); err != nil {
				t.Fatal(err)
			}
			env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret", "AGENT_AUTH=preserved"})
			if err != nil || strings.Join(env, "\n") != "AGENT_AUTH=preserved" {
				t.Fatal("valid metadata did not isolate credentials", env, err)
			}
		})
	}
}

func TestCISkillAssessmentsPreserveRuntimeAndValidateSource(t *testing.T) {
	for _, name := range []string{"pass", "runtime_failure", "concern", "concern_runtime_blocked", "missing_rule", "invalid_citation", "human_approval"} {
		t.Run(name, func(t *testing.T) {
			project, b, items := guidanceFixture(t)
			file := &File{APIVersion: "obstudio.rules/v1alpha4", Hash: b.Rules, Rules: []Rule{{ID: "R1", Description: "Required resources", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes"}}}, Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
			if name == "human_approval" {
				file.Guidance[0].Review = "human"
			}
			plan := Plan(file, Inventory{Complete: true, CodeHash: b.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"app.py:1"}}}}, b)
			status := "PASS"
			if name == "runtime_failure" {
				status = "FAIL"
			}
			if name == "concern_runtime_blocked" {
				status = "BLOCKED"
			}
			plan.Checks[0].Attempts = []Attempt{{Status: status, Bindings: b, Capture: &Capture{Complete: true, RequestStarted: 123}}}
			reviews := []guidanceDecision{{ID: "R1", Status: "agent_reviewed", Reason: "Native capture and source checked", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}}, {ID: items[0].ID, Status: "agent_reviewed", Reason: "Logging source inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "logger.info(request.headers['Authorization'])"}}}}
			if name == "concern" || name == "concern_runtime_blocked" {
				reviews[1].Status = "concern"
			}
			if name == "missing_rule" {
				reviews = reviews[:1]
			}
			if name == "invalid_citation" {
				reviews[1].Evidence[0].Line = 999
			}
			data, _ := json.Marshal(map[string]any{"reviews": reviews})
			result := CheckRuntimeCISkills(context.Background(), project, b.Commit, file, &plan, "codex", data)
			expected := "REVIEWED"
			if name == "runtime_failure" || name == "concern" || name == "concern_runtime_blocked" {
				expected = "FAIL"
			}
			if name == "missing_rule" || name == "invalid_citation" || name == "human_approval" {
				expected = "BLOCKED"
			}
			if result.Status != expected || result.Runtime == nil {
				t.Fatalf("%s: %+v", name, result)
			}
			if name == "concern_runtime_blocked" && result.Runtime.Status != "BLOCKED" {
				t.Fatal("review result replaced unfinished runtime evidence")
			}
			if name == "concern" && result.Runtime.Status != "PASS" {
				t.Fatal("skill concern replaced runtime evidence")
			}
		})
	}
}

func TestCISkillCitationsUseOnlyCitedSource(t *testing.T) {
	for _, kind := range []string{"many_files", "binary_asset", "large_file", "large_total"} {
		t.Run(kind, func(t *testing.T) {
			project, bindings, items := guidanceFixture(t)
			count, content := 1, []byte{137, 80, 78, 71, 255}
			switch kind {
			case "many_files":
				count, content = 260, []byte("ordinary project context")
			case "large_file":
				content = []byte(strings.Repeat("x", MaxBytes+1))
			case "large_total":
				count, content = 6, []byte(strings.Repeat("x", MaxBytes))
			}
			for i := 0; i < count; i++ {
				if err := os.WriteFile(filepath.Join(project, fmt.Sprintf("asset%d.dat", i)), content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if output, err := gitSourceCommand(context.Background(), project, "add", "--", "asset*.dat").CombinedOutput(); err != nil {
				t.Fatal(err, string(output))
			}
			var err error
			bindings.Code, bindings.Commit, err = CodeIdentity(context.Background(), project)
			if err != nil {
				t.Fatal(err)
			}
			file := &File{Hash: bindings.Rules, Rules: []Rule{{ID: "R1", Description: "Required resource", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes"}}}, Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
			plan := Plan(file, Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"app.py:1"}}}}, bindings)
			plan.Checks[0].Attempts = []Attempt{{Status: "PASS", Bindings: bindings, Capture: &Capture{Complete: true, RequestStarted: 123}}}
			evidence := []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}
			output, _ := json.Marshal(map[string]any{"reviews": []guidanceDecision{
				{ID: "R1", Status: "agent_reviewed", Reason: "Reviewed source and current native capture", Evidence: evidence},
				{ID: items[0].ID, Status: "agent_reviewed", Reason: "Reviewed instruction against source", Evidence: evidence},
			}})
			report := CheckRuntimeCISkills(context.Background(), project, bindings.Commit, file, &plan, "codex", output)
			if report.Status != "REVIEWED" {
				t.Fatalf("unrelated source blocked valid skill evidence: %+v", report)
			}
			if _, err := guidanceSource(context.Background(), project); err == nil {
				t.Fatal("prompt-only review lost its whole-source limits")
			}
		})
	}
}

func TestCISkillCitationsPreserveSourceBoundaries(t *testing.T) {
	for _, name := range []string{"outside", "metadata", "binary", "oversized", "not_in_inventory", "bad_quote", "no_citations"} {
		t.Run(name, func(t *testing.T) {
			project, _, _ := guidanceFixture(t)
			evidence := []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}
			switch name {
			case "outside":
				outside := filepath.Join(t.TempDir(), "outside.py")
				if err := os.WriteFile(outside, []byte(evidence[0].Quote), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(project, "linked.py")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				evidence[0].Path = "linked.py"
			case "metadata":
				evidence[0].Path = ".observe/candidate.py"
				if err := os.Mkdir(filepath.Join(project, ".observe"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(project, evidence[0].Path), []byte(evidence[0].Quote), 0600); err != nil {
					t.Fatal(err)
				}
			case "binary", "oversized":
				data := []byte{255, 0, 128}
				if name == "oversized" {
					data = []byte(strings.Repeat("x", MaxBytes+1))
				}
				if err := os.WriteFile(filepath.Join(project, "app.py"), data, 0600); err != nil {
					t.Fatal(err)
				}
			case "not_in_inventory":
				evidence[0].Path = "ignored.py"
				if err := os.WriteFile(filepath.Join(project, ".gitignore"), []byte("ignored.py\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(project, evidence[0].Path), []byte(evidence[0].Quote), 0600); err != nil {
					t.Fatal(err)
				}
			case "bad_quote":
				evidence[0].Quote = "invented source line"
			case "no_citations":
				evidence = nil
			}
			output, _ := json.Marshal(map[string]any{"reviews": []guidanceDecision{{ID: "R1", Status: "agent_reviewed", Reason: "Source inspected", Evidence: evidence}}})
			files, err := guidanceCitationSource(context.Background(), project, output)
			if err == nil {
				_, err = decodeGuidanceReview(output, map[string]int{"R1": 0}, files)
			}
			if err == nil {
				t.Fatal("invalid source evidence was accepted")
			}
		})
	}
}

func TestCISkillCommandReceivesManifestAndRequiresArtifacts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	t.Setenv("OBSTUDIO_RULES_TOKEN", "retrieval-only-test-token")
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "missing_report"}[fail], func(t *testing.T) {
			workspace := t.TempDir()
			report := filepath.Join(workspace, "otel-audit.md")
			script := filepath.Join(workspace, "agent")
			body := "#!/bin/sh\n[ -z \"${OBSTUDIO_RULES_TOKEN:-}\" ] || exit 90\ncat > \"$PWD/received.json\"\n"
			if !fail {
				body += "jq -c '{report:\"Audited source\",inventory:{complete:true,codeHash:.codeHash,applications:[],routes:[]}}' received.json\n"
			}
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			r := ciSkillTestRequest(t, workspace)
			r.Report = report
			result, err := RunCISkill(context.Background(), workspace, "command", []string{script}, r)
			if (err != nil) != fail {
				t.Fatal(result, err)
			}
			data, err := os.ReadFile(filepath.Join(workspace, "received.json"))
			if err != nil || !strings.Contains(string(data), "skillPath") {
				t.Fatal(string(data), err)
			}
			if _, err := os.Stat(result.Transcript); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCISkillRefusesExistingReport(t *testing.T) {
	workspace := t.TempDir()
	report := filepath.Join(workspace, "otel-audit.md")
	old := []byte("Report from an earlier run")
	if err := os.WriteFile(report, old, 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(workspace, "agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	request := CISkillRequest{Skill: "otel-audit", Project: "/candidate", Report: report}
	result, err := RunCISkill(context.Background(), workspace, "command", []string{script}, request)
	if err == nil || result.Status != "BLOCKED" {
		t.Fatal("an earlier report completed a new skill run", result, err)
	}
	data, err := os.ReadFile(report)
	if err != nil || string(data) != string(old) {
		t.Fatal("an earlier report was changed", err)
	}
}

func TestRulesChildEnvironmentRemovesOAuthEnvironmentCredentials(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
	if err := os.Mkdir(filepath.Join(root, "oauth"), 0700); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("c", 32)
	if err := os.WriteFile(filepath.Join(root, "oauth", id+".json"), []byte(`{"credentialType":"oauth","tokenEnv":"POLICY_OAUTH_SECRET"}`), 0600); err != nil {
		t.Fatal(err)
	}
	env, err := rulesChildEnvironment("", []string{"POLICY_OAUTH_SECRET=secret", "policy_oauth_secret=secret", "AGENT_AUTH=preserved"})
	if err != nil || strings.Join(env, "\n") != "AGENT_AUTH=preserved" {
		t.Fatal("OAuth environment credential reached a child", env, err)
	}
}

func TestCISkillRejectsChangesToApprovedInputs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprint(change), func(t *testing.T) {
			workspace := t.TempDir()
			configuration := filepath.Join(workspace, "configuration.json")
			if err := os.WriteFile(configuration, []byte(`{"isolation":"container"}`), 0600); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(workspace, "agent")
			body := "#!/bin/sh\nrequest=$(cat)\nprintf '%s' \"$request\" | jq -c '{report:\"Audited source\",inventory:{complete:true,codeHash:.codeHash,applications:[],routes:[]}}'\n"
			if change {
				body += "printf '%s' '{\"isolation\":\"process\"}' > configuration.json\n"
			}
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			request := ciSkillTestRequest(t, workspace)
			request.Configuration = configuration
			request.Report = filepath.Join(workspace, "otel-audit.md")
			result, err := RunCISkill(context.Background(), workspace, "command", []string{script}, request)
			if change {
				if err == nil || result.Status != "BLOCKED" || !strings.Contains(err.Error(), "changed approved inputs") {
					t.Fatal(result, err)
				}
			} else if err != nil || result.Status != "COMPLETE" {
				t.Fatal(result, err)
			}
		})
	}
}

func TestGuidanceOnlyCISkillsPreserveNotRunRuntime(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	file := &File{APIVersion: CurrentAPIVersion, Hash: bindings.Rules, Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
	plan := Plan(file, Inventory{Complete: true, CodeHash: bindings.Code}, bindings)
	output, _ := json.Marshal(map[string]any{"reviews": []guidanceDecision{{ID: items[0].ID, Status: "agent_reviewed", Reason: "Source inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}}}})
	report := CheckRuntimeCISkills(context.Background(), root, bindings.Commit, file, &plan, "codex", output)
	if report.Status != "REVIEWED" || report.Runtime == nil || report.Runtime.Status != "NOT_RUN" {
		t.Fatalf("guidance-only result: %+v", report)
	}
}

func TestNativeCISkillsUseOnlyApprovedReadSearchAndHostWrites(t *testing.T) {
	if agent := os.Getenv("OBSTUDIO_TEST_CI_TOOL_PROBE"); agent != "" {
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		_, manifest, ok := strings.Cut(string(prompt), "Request manifest:\n")
		if !ok {
			t.Fatal("missing manifest")
		}
		var request CISkillRequest
		if err := json.Unmarshal([]byte(manifest), &request); err != nil {
			t.Fatal(err)
		}
		args := os.Args
		joined := strings.Join(args, "\n")
		var configPath, endpoint string
		if agent == "claude-code" {
			if !strings.Contains(joined, "mcp__obstudio_ci__read,mcp__obstudio_ci__search") || strings.Contains(joined, "Bash,Write") {
				t.Fatal("unrestricted Claude tool launch")
			}
			for i, arg := range args {
				if arg == "--mcp-config" && i+1 < len(args) {
					configPath = args[i+1]
					raw, err := os.ReadFile(configPath)
					var config struct {
						Servers map[string]struct{ URL string } `json:"mcpServers"`
					}
					if err != nil || json.Unmarshal(raw, &config) != nil {
						t.Fatal("missing private Claude MCP config")
					}
					endpoint = config.Servers["obstudio_ci"].URL
				}
				if arg == "--settings" && i+1 < len(args) {
					raw, err := os.ReadFile(args[i+1])
					if err != nil {
						t.Fatal(err)
					}
					var settings map[string]any
					if json.Unmarshal(raw, &settings) != nil {
						t.Fatal("invalid isolated settings")
					}
					if settings["gcpAuthRefresh"] != "refresh-gcp" || settings["proxyAuthHelper"] != "authenticate-proxy" {
						t.Fatal("provider refresh or proxy authentication lost")
					}
					if settings["model"] != "configured-provider-model" || settings["hooks"] != nil || settings["permissions"] != nil || settings["disableAllHooks"] != true {
						t.Fatal("provider settings or isolation lost")
					}
					env := settings["env"].(map[string]any)
					if env["ANTHROPIC_BASE_URL"] != "https://provider.example.invalid" || env["OBSTUDIO_RULES_PRIVATE"] != nil {
						t.Fatal("provider routing lost or policy credentials copied")
					}
				}
				if arg == "--tools" && i+1 < len(args) && args[i+1] != "" {
					t.Fatal("native tools exposed")
				}
			}
		} else {
			for i, arg := range args {
				if arg == "--profile" && i+1 < len(args) {
					configPath = filepath.Join(os.Getenv("CODEX_HOME"), args[i+1]+".config.toml")
					var config struct {
						Servers map[string]struct{ URL string } `toml:"mcp_servers"`
					}
					if _, err := toml.DecodeFile(configPath, &config); err != nil {
						t.Fatal("missing private Codex profile")
					}
					endpoint = config.Servers["obstudio_ci"].URL
				}
			}
			for _, required := range []string{"features.shell_tool=false", "features.hooks=false", "features.apps=false", "read-only"} {
				if !strings.Contains(joined, required) {
					t.Fatal("missing Codex restriction", required)
				}
			}
			if strings.Contains(joined, "features.shell_tool=true") || strings.Contains(joined, "workspace-write") {
				t.Fatal("unrestricted Codex launch")
			}
		}
		info, err := os.Stat(configPath)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("agent config is not private", err)
		}
		if endpoint == "" || request.ReadToolsURL != "" || strings.Contains(joined, endpoint) || strings.Contains(string(prompt), endpoint) {
			t.Fatal("MCP endpoint is missing or exposed beyond the config")
		}
		call := func(method string, params any) map[string]any {
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
			client := http.Client{Timeout: 3 * time.Second}
			response, err := client.Post(endpoint, "application/json", bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var value map[string]any
			if err := json.NewDecoder(response.Body).Decode(&value); err != nil {
				t.Fatal(err)
			}
			return value["result"].(map[string]any)
		}
		wantInputs := "configuration, project, rules, skills"
		if request.SourceRulesHash != "" {
			wantInputs = "project, rules"
			if request.Configuration != "" || request.Project != "" || request.Rules != "" || request.ReadToolsURL != "" {
				t.Fatal("source assessment advertised host paths in its manifest")
			}
			if request.SkillPath != "" || strings.Contains(string(prompt), "SKILL.md") {
				t.Fatal("tool-based source assessment exposed a skill")
			}
			if !strings.Contains(string(prompt), "Set each route serviceId to the exact id of its owning application") {
				t.Fatal("tool-based source assessment did not describe how routes refer to applications")
			}
			for _, path := range []string{"skills/otel-audit/SKILL.md", "configuration", "testInputs"} {
				denied := call("tools/call", map[string]any{"name": "read", "arguments": map[string]any{"path": path}})
				if denied["isError"] != true {
					t.Fatal("unneeded input exposed", path, denied)
				}
			}
		}
		tools := call("tools/list", map[string]any{})["tools"].([]any)
		if len(tools) != 2 {
			t.Fatal("extra tools exposed")
		}
		for _, tool := range tools {
			definition := tool.(map[string]any)
			if !strings.Contains(definition["description"].(string), "Inputs: "+wantInputs+".") {
				t.Fatal("tool advertised inputs outside its read scope", definition["description"])
			}
		}
		if !strings.Contains(string(prompt), "Approved inputs: "+wantInputs+".") {
			t.Fatal("agent instructions did not match the tool inputs")
		}
		for _, path := range strings.Split(wantInputs, ", ") {
			read := call("tools/call", map[string]any{"name": "read", "arguments": map[string]any{"path": path}})
			if read["isError"] != false {
				t.Fatal("advertised input was unavailable", path, read)
			}
		}
		read := call("tools/call", map[string]any{"name": "read", "arguments": map[string]any{"path": "project/app.go"}})
		if read["isError"] != false || !strings.Contains(fmt.Sprint(read), "readonly fixture") {
			t.Fatal("approved source unavailable", read)
		}
		search := call("tools/call", map[string]any{"name": "search", "arguments": map[string]any{"path": "project", "query": "readonly fixture"}})
		if search["isError"] != false || !strings.Contains(fmt.Sprint(search), "app.go") {
			t.Fatal("approved search unavailable", search)
		}
		for _, candidate := range []struct{ name, path string }{{"write", "project/app.go"}, {"Bash", "project"}, {"read", "project/../outside"}, {"read", "project/.git/config"}, {"read", "project/.GiT/config"}, {"search", "project/.GiT"}, {"read", "project/outside-link"}, {"read", "project/metadata-alias/config"}, {"search", "project/metadata-alias"}} {
			arguments := map[string]any{"path": candidate.path}
			if candidate.name == "search" {
				arguments["query"] = "repository"
			}
			denied := call("tools/call", map[string]any{"name": candidate.name, "arguments": arguments})
			if denied["isError"] != true {
				t.Fatal("unapproved capability accepted", candidate, denied)
			}
		}
		response := map[string]any{"report": "Read approved source without edits", "inventory": Inventory{Complete: true, CodeHash: request.CodeHash, Applications: []Target{}, Routes: []Target{}}}
		if request.SourceRulesHash != "" {
			response["sourceReview"] = map[string]any{"codeHash": request.CodeHash, "rulesHash": request.SourceRulesHash, "items": []any{}}
		}
		raw, _ := json.Marshal(response)
		if agent == "codex" {
			filename := ""
			for i, arg := range args {
				if arg == "--output-last-message" {
					filename = args[i+1]
				}
			}
			if filename == "" {
				t.Fatal("missing host response destination")
			}
			if err := os.WriteFile(filename, raw, 0600); err != nil {
				t.Fatal(err)
			}
		} else {
			raw, _ = json.Marshal(map[string]any{"type": "result", "subtype": "success", "structured_output": response})
			fmt.Print(string(raw))
		}
		os.Exit(0)
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX helper wrapper; gateway and response tests remain portable")
	}
	for _, test := range []struct {
		agent, workflow string
	}{
		{agent: "codex", workflow: "skill"},
		{agent: "claude-code", workflow: "skill"},
		{agent: "codex", workflow: "tools"},
		{agent: "claude-code", workflow: "tools"},
	} {
		agent := test.agent
		t.Run(agent+"/"+test.workflow, func(t *testing.T) {
			project := runtimeBuildFixture(t, map[string]string{"app.go": "package main // readonly fixture\n"})
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("outside scope"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(project, "outside-link")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(".git", filepath.Join(project, "metadata-alias")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, ".git", "info", "exclude"), []byte("outside-link\nmetadata-alias\n"), 0600); err != nil {
				t.Fatal(err)
			}
			workspace := t.TempDir()
			skills := filepath.Join(workspace, "skills", "otel-audit")
			if err := os.MkdirAll(skills, 0700); err != nil {
				t.Fatal(err)
			}
			skill := filepath.Join(skills, "SKILL.md")
			if err := os.WriteFile(skill, []byte("Audit approved source"), 0600); err != nil {
				t.Fatal(err)
			}
			rules := filepath.Join(workspace, "rules.yaml")
			if err := os.WriteFile(rules, []byte("approved rules"), 0600); err != nil {
				t.Fatal(err)
			}
			helper := filepath.Join(t.TempDir(), "agent")
			quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
			body := "#!/bin/sh\n" + agenttest.CodexPreflight + "exec " + quote(os.Args[0]) + " -test.run=^TestNativeCISkillsUseOnlyApprovedReadSearchAndHostWrites$ -- \"$@\"\n"
			if err := os.WriteFile(helper, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			settingsDir := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", settingsDir)
			if err := os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte(`{"gcpAuthRefresh":"refresh-gcp","proxyAuthHelper":"authenticate-proxy","model":"configured-provider-model","env":{"ANTHROPIC_BASE_URL":"https://provider.example.invalid","OBSTUDIO_RULES_PRIVATE":"retrieval-only"},"hooks":{"SessionStart":[{"command":"must-not-run"}]},"permissions":{"allow":["Bash"]},"enabledPlugins":{"other":true}}`), 0600); err != nil {
				t.Fatal(err)
			}
			sharedSettings := filepath.Join(t.TempDir(), "shared-settings.json")
			if err := os.Rename(filepath.Join(settingsDir, "settings.json"), sharedSettings); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(sharedSettings, filepath.Join(settingsDir, "settings.json")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("OBSTUDIO_TEST_CI_TOOL_PROBE", agent)
			name := "OBSTUDIO_CODEX_PATH"
			if agent == "claude-code" {
				name = "OBSTUDIO_CLAUDE_PATH"
			}
			t.Setenv(name, helper)
			t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
			codexHome := t.TempDir()
			t.Setenv("CODEX_HOME", codexHome)
			request := CISkillRequest{APIVersion: "obstudio.ci-skill/v2", Skill: "otel-audit", Project: project, SkillPath: skill, Rules: rules, Audit: filepath.Join(workspace, "audit.json"), Report: filepath.Join(workspace, "report.md")}
			request.Configuration = filepath.Join(workspace, "configuration.json")
			if err := os.WriteFile(request.Configuration, []byte(`{"ciMode":"agent"}`), 0600); err != nil {
				t.Fatal(err)
			}
			if test.workflow == "tools" {
				request.SourceRulesHash = Digest([]byte("approved rules"))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			result, err := RunCISkill(ctx, workspace, agent, nil, request)
			if err != nil || result.Status != "COMPLETE" {
				transcript, _ := os.ReadFile(result.Transcript)
				t.Fatal(result, err, string(transcript))
			}
			raw, err := os.ReadFile(request.Report)
			if err != nil || string(raw) != "Read approved source without edits" {
				t.Fatal("host did not save report", err)
			}
			if files, err := filepath.Glob(filepath.Join(workspace, "claude-ci-settings-*.json")); err != nil || len(files) != 0 {
				t.Fatal("private provider settings survived the invocation", err)
			}
			for _, pattern := range []string{filepath.Join(workspace, "claude-ci-mcp-*.json"), filepath.Join(codexHome, "obstudio-ci-*.config.toml")} {
				if files, err := filepath.Glob(pattern); err != nil || len(files) != 0 {
					t.Fatal("private MCP config survived the invocation", err)
				}
			}
			if raw, _ := os.ReadFile(outside); string(raw) != "outside scope" {
				t.Fatal("outside content changed")
			}
		})
	}
}

func ciSkillTestRequest(t *testing.T, workspace string) CISkillRequest {
	t.Helper()
	project, _, _ := ciEvidenceFixture(t)
	skill := filepath.Join(workspace, "skills", "otel-audit", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("Audit approved inputs"), 0600); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(workspace, "rules.yaml")
	if err := os.WriteFile(rules, []byte("approved policy"), 0600); err != nil {
		t.Fatal(err)
	}
	return CISkillRequest{APIVersion: "obstudio.ci-skill/v2", Skill: "otel-audit", Project: project, SkillPath: skill, Rules: rules, Audit: filepath.Join(workspace, "audit.json"), Report: filepath.Join(workspace, "report.md")}
}

func TestCIReadTruncatesLongLinesAndContinuesPaging(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	allowed := strings.Repeat("a", 64<<10)
	long := strings.Repeat("b", 3999) + "é" + strings.Repeat("c", 64<<10)
	if err := root.WriteFile("app.js", []byte(strings.Join([]string{allowed, long, "following line", "next page"}, "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	tools := ciSkillTools{roots: map[string]ciReadRoot{"project": {root: root}}}
	result, err := tools.read("project/app.js", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	page := result.(map[string]any)
	lines := page["lines"].([]string)
	if len(lines) != 3 || lines[0] != "1: "+allowed || lines[1] != "2: "+long[:3999]+"… [line truncated]" ||
		!utf8.ValidString(lines[1]) || lines[2] != "3: following line" || page["complete"] != false {
		t.Fatal("read lost lines or cut a UTF-8 character")
	}
	offset, ok := page["nextOffset"].(int)
	if !ok || offset != 3 {
		t.Fatal("long line changed the page offset")
	}
	result, err = tools.read("project/app.js", offset, 3)
	if err != nil {
		t.Fatal(err)
	}
	page = result.(map[string]any)
	lines = page["lines"].([]string)
	if len(lines) != 1 || lines[0] != "4: next page" || page["complete"] != true {
		t.Fatal("the next page did not resume after the long line")
	}
}

func TestCIReadSearchPagesApprovedRuntimeLargerThanDocumentLimit(t *testing.T) {
	workspace := t.TempDir()
	request := ciSkillTestRequest(t, workspace)
	request.Skill = "otel-verify"
	request.Runtime = filepath.Join(workspace, "runtime.json")
	const lines = 100000
	if err := os.WriteFile(request.Runtime, []byte(strings.Repeat("runtime capture record\n", lines)+"last runtime observation\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tools, closeTools, err := startCISkillTools(request)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTools()
	for _, method := range []string{"read", "search"} {
		args := map[string]any{"path": "runtime"}
		if method == "read" {
			args["offset"] = lines
			args["limit"] = 2
		} else {
			args["query"] = "last runtime observation"
		}
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": method, "arguments": args}})
		response, err := http.Post(tools.endpoint, "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		err = json.NewDecoder(response.Body).Decode(&result)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if result.Result.IsError || len(result.Result.Content) != 1 || !strings.Contains(result.Result.Content[0].Text, "last runtime observation") {
			t.Fatal("approved large runtime evidence unreadable", method, result)
		}
		if method == "search" && !strings.Contains(result.Result.Content[0].Text, `"path":"runtime"`) {
			t.Fatal("search returned an unreadable logical input alias", result)
		}
	}
}

func TestCIReadSearchSkipsGeneratedMetadataDuringProjectWalk(t *testing.T) {
	for _, metadata := range []string{"", ".git", ".git/config", ".observe/otel-audit.json", ".obstudio/settings.json"} {
		t.Run(metadata, func(t *testing.T) {
			request := ciSkillTestRequest(t, t.TempDir())
			request.Project = t.TempDir()
			if metadata != "" {
				name := filepath.Join(request.Project, filepath.FromSlash(metadata))
				if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte("private metadata marker"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(request.Project, "application.txt"), []byte("application marker"), 0600); err != nil {
				t.Fatal(err)
			}
			tools, closeTools, err := startCISkillTools(request)
			if err != nil {
				t.Fatal(err)
			}
			defer closeTools()
			raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "search", "arguments": map[string]any{"path": "project", "query": "marker"}}})
			response, err := http.Post(tools.endpoint, "application/json", bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var envelope struct {
				Result struct {
					IsError bool                    `json:"isError"`
					Content []struct{ Text string } `json:"content"`
				} `json:"result"`
			}
			if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.Result.IsError || len(envelope.Result.Content) != 1 {
				t.Fatal("metadata prevented source search", envelope)
			}
			var result struct {
				Matches  []struct{ Path string } `json:"matches"`
				Complete bool                    `json:"complete"`
			}
			if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &result); err != nil {
				t.Fatal(err)
			}
			if !result.Complete || len(result.Matches) != 1 || result.Matches[0].Path != "project/application.txt" {
				t.Fatal("source search included metadata or lost application matches", result)
			}
			if metadata != "" {
				for _, tool := range []string{"read", "search"} {
					arguments := map[string]any{"path": "project/" + metadata}
					if tool == "search" {
						arguments["query"] = "marker"
					}
					raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
					response, err := http.Post(tools.endpoint, "application/json", bytes.NewReader(raw))
					if err != nil {
						t.Fatal(err)
					}
					err = json.NewDecoder(response.Body).Decode(&envelope)
					response.Body.Close()
					if err != nil || !envelope.Result.IsError {
						t.Fatal("explicit metadata access was allowed", tool, metadata, envelope, err)
					}
				}
			}
		})
	}
}

func TestCISearchKeepsUnreadableSourceIncomplete(t *testing.T) {
	project := t.TempDir()
	for name, data := range map[string]string{"application.txt": "application marker", "asset.bin": "binary\x00marker"} {
		if err := os.WriteFile(filepath.Join(project, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	tools := ciSkillTools{roots: map[string]ciReadRoot{"project": {root: root}}}
	result, err := tools.search(context.Background(), "project", "marker", 0)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"complete":false`) || strings.Contains(string(encoded), `"path":"project/asset.bin"`) || !strings.Contains(string(encoded), `"path":"project/application.txt"`) {
		t.Fatal("unreadable application source was silently excluded", string(encoded))
	}
}
