//go:build !windows

package organizationrules

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func installModelTestAgent(t *testing.T, name string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(binary, "'", "'\\''") + "' -test.run='^TestModelCatalogHelper$' -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(directory, name), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	t.Setenv("OBSTUDIO_TEST_MODEL_HELPER", "1")
}

func TestModelCatalogHelper(t *testing.T) {
	if os.Getenv("OBSTUDIO_TEST_MODEL_HELPER") != "1" {
		return
	}
	if os.Getenv("OBSTUDIO_TEST_AGENT_ENV_CHECK") == "1" {
		for _, name := range []string{"RULES_READ_TOKEN", "CI_JOB_TOKEN", "OBSTUDIO_RULES_PRIVATE", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET", "SELECTED_RULES_SECRET"} {
			if os.Getenv(name) != "" {
				os.Exit(20)
			}
		}
		for _, name := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "PRIVATE_PROVIDER_KEY"} {
			if os.Getenv(name) != "test-provider-auth" {
				os.Exit(21)
			}
		}
	}
	args := os.Args
	if marker := os.Getenv("OBSTUDIO_TEST_MODEL_ARGS"); marker != "" && !slices.Contains(args, "app-server") {
		output := os.Getenv("OBSTUDIO_TEST_REVIEW_OUTPUT")
		if output == "" {
			output = `{"units":[],"informational":[]}`
		}
		data, _ := json.Marshal(args)
		_ = os.WriteFile(marker, data, 0600)
		if os.Getenv("OBSTUDIO_TEST_CI_SKILL_RESULT") != "" {
			prompt, _ := io.ReadAll(os.Stdin)
			_, manifest, ok := strings.Cut(string(prompt), "Request manifest:\n")
			var request CISkillRequest
			if !ok || json.Unmarshal([]byte(manifest), &request) != nil {
				os.Exit(22)
			}
			result, _ := json.Marshal(map[string]any{
				"report":    "Audited application source",
				"inventory": Inventory{Complete: true, CodeHash: request.CodeHash, Applications: []Target{}, Routes: []Target{}},
				"sourceReview": map[string]any{
					"codeHash":  request.CodeHash,
					"rulesHash": request.SourceRulesHash,
					"items":     []any{},
				},
			})
			output = string(result)
		} else {
			_, _ = os.Stdin.Read(make([]byte, 1))
		}
		for i, arg := range args {
			if arg == "--output-schema" && i+1 < len(args) {
				data, err := os.ReadFile(args[i+1])
				if err != nil {
					os.Exit(2)
				}
				_ = os.WriteFile(marker+".schema", data, 0600)
			}
		}
		for i, arg := range args {
			if arg == "--output-last-message" && i+1 < len(args) {
				_ = os.WriteFile(args[i+1], []byte(output), 0600)
				os.Exit(0)
			}
		}
		encoded, _ := json.Marshal(map[string]any{"type": "result", "subtype": "success", "structured_output": json.RawMessage(output)})
		fmt.Print(string(encoded))
		os.Exit(0)
	}
	mode := os.Getenv("OBSTUDIO_TEST_MODEL_MODE")
	if mode == "hang" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var request map[string]any
		_ = json.Unmarshal(scanner.Bytes(), &request)
		if request["type"] == "control_request" {
			if mode == "empty" {
				fmt.Println(`{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"models":[]}}}`)
			} else {
				fmt.Println(`{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"models":[{"value":"default","displayName":"Recommended"},{"value":"opus","displayName":"Opus","supportsEffort":true,"supportedEffortLevels":["low","high","high","--bad"]},{"value":"opus","displayName":"duplicate"},{"value":"--unsafe","displayName":"unsafe"}],"account":{"secret":"PRIVATE"}}}}`)
			}
			continue
		}
		switch request["method"] {
		case "initialize":
			fmt.Println(`{"id":1,"result":{}}`)
		case "config/read":
			if mode == "conversion-mcp" || mode == "conversion-managed-mcp" {
				disabled := slices.Contains(args, "mcp_servers.fixture.enabled=false") && mode != "conversion-managed-mcp"
				fmt.Printf("{\"id\":2,\"result\":{\"config\":{\"mcp_servers\":{\"fixture\":{\"enabled\":%t}}}}}\n", !disabled)
				continue
			}
			if mode == "malformed-config" {
				fmt.Println(`{"id":2,"result":[]}`)
				continue
			}
			provider := "openai"
			if mode == "custom" {
				provider = "custom"
			}
			fmt.Printf("{\"id\":2,\"result\":{\"config\":{\"model\":\"configured\",\"model_provider\":%q,\"private\":\"PRIVATE\"}}}\n", provider)
		case "configRequirements/read":
			if mode == "conversion-pinned-apps" {
				fmt.Println(`{"id":3,"result":{"requirements":{"featureRequirements":{"apps":true}}}}`)
			} else {
				fmt.Println(`{"id":3,"result":{"requirements":null}}`)
			}
		case "account/gatewayOAuth/read":
			if mode == "unsupported-gateway" {
				fmt.Println(`{"id":4,"error":{"code":-32601,"message":"Method not found"}}`)
			} else if mode == "gateway-error" {
				fmt.Println(`{"id":4,"error":{"code":-32603,"message":"Gateway unavailable"}}`)
			} else if mode == "auth" {
				fmt.Println(`{"id":4,"result":{"required":true,"status":"notReady"}}`)
			} else {
				fmt.Println(`{"id":4,"result":{"required":false}}`)
			}
		case "model/list":
			if mode == "empty" {
				fmt.Println(`{"id":3,"result":{"data":[],"nextCursor":null}}`)
				continue
			}
			if mode == "malformed-models" {
				fmt.Println(`{"id":3,"result":[]}`)
				continue
			}
			params, _ := request["params"].(map[string]any)
			if params["cursor"] == "second" {
				fmt.Println(`{"id":3,"result":{"data":[{"model":"other","displayName":"Other"}],"nextCursor":null}}`)
			} else {
				fmt.Println(`{"id":3,"result":{"data":[{"model":"other","displayName":"Other","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"},{"reasoningEffort":"high"},{"reasoningEffort":"--bad"}],"defaultReasoningEffort":"high"}],"nextCursor":"second"}}`)
			}
		}
	}
	os.Exit(0)
}

func TestGuidanceAgentsRequestReviewOutputInsteadOfConversionUnits(t *testing.T) {
	for _, agent := range []string{"claude-code", "codex"} {
		t.Run(agent, func(t *testing.T) {
			root, bindings, items := guidanceFixture(t)
			originalPath := os.Getenv("PATH")
			command := "claude"
			if agent == "codex" {
				command = "codex"
			}
			installModelTestAgent(t, command)
			t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+originalPath)
			marker := filepath.Join(t.TempDir(), "arguments.json")
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
			t.Setenv("OBSTUDIO_TEST_REVIEW_OUTPUT", `{"reviews":[{"id":"G-PRIVACY","status":"concern","reason":"The header reaches the logger","evidence":[{"path":"app.py","line":2,"quote":"logger.info(request.headers['Authorization'])"}]}]}`)
			result := ReviewGuidance(context.Background(), root, items, bindings, agent, nil)
			if len(result) != 1 || result[0].Status != "concern" {
				t.Fatalf("agent review did not complete: %+v", result)
			}
			var args []string
			data, err := os.ReadFile(marker)
			if err != nil || json.Unmarshal(data, &args) != nil {
				t.Fatal("missing agent invocation", err)
			}
			var raw []byte
			for i, arg := range args {
				if arg == "--json-schema" && i+1 < len(args) {
					raw = []byte(args[i+1])
				}
			}
			if agent == "codex" {
				raw, _ = os.ReadFile(marker + ".schema")
			}
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if json.Unmarshal(raw, &schema) != nil || schema.Properties["reviews"] == nil || schema.Properties["units"] != nil {
				t.Fatalf("review requested the wrong response format: %s", raw)
			}
		})
	}
}

func TestConversionModelCatalogsAndIsolation(t *testing.T) {
	for _, test := range []struct{ agent, binary string }{{"codex", "codex"}, {"claude-code", "claude"}} {
		t.Run(test.agent, func(t *testing.T) {
			installModelTestAgent(t, test.binary)
			catalog, err := ListConversionModels(context.Background(), test.agent)
			if err != nil || len(catalog.Models) != 1 {
				t.Fatal(catalog, err)
			}
			data, _ := json.Marshal(catalog)
			if strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "unsafe") {
				t.Fatal(string(data))
			}
			if test.agent == "codex" {
				if catalog.DefaultModel != "configured" || catalog.DefaultAvailable == nil || *catalog.DefaultAvailable {
					t.Fatal(catalog)
				}
				t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "custom")
				custom, err := ListConversionModels(context.Background(), test.agent)
				if err != nil || custom.DefaultAvailable != nil {
					t.Fatal(custom, err)
				}
				t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "auth")
				if _, err := ListConversionModels(context.Background(), test.agent); err == nil || !strings.Contains(err.Error(), "sign in") {
					t.Fatal(err)
				}
			} else if catalog.DefaultModel != "" || catalog.Models[0].ID != "opus" {
				t.Fatal(catalog)
			}
		})
	}
}

func TestAgentLaunchersKeepProviderAuthAndFilterRulesCredentials(t *testing.T) {
	for _, agent := range []string{"codex", "claude-code"} {
		t.Run(agent, func(t *testing.T) {
			root, bindings, items := guidanceFixture(t)
			originalPath := os.Getenv("PATH")
			binary := "codex"
			if agent == "claude-code" {
				binary = "claude"
			}
			installModelTestAgent(t, binary)
			t.Setenv("OBSTUDIO_"+strings.ToUpper(binary)+"_PATH", filepath.Join(os.Getenv("PATH"), binary))
			t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+originalPath)
			t.Setenv("CODEX_HOME", t.TempDir())
			t.Setenv("OBSTUDIO_TEST_AGENT_ENV_CHECK", "1")
			storeDir := t.TempDir()
			t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", storeDir)
			id := strings.Repeat("a", 32)
			metadata, err := json.Marshal(Connection{ID: id, Name: "Read-only rules", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: "private-token", TokenEnv: "SELECTED_RULES_SECRET"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(storeDir, id+".json"), metadata, 0600); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"RULES_READ_TOKEN", "CI_JOB_TOKEN", "OBSTUDIO_RULES_PRIVATE", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET", "SELECTED_RULES_SECRET"} {
				t.Setenv(name, "test-unrelated-secret")
			}
			for _, name := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "PRIVATE_PROVIDER_KEY"} {
				t.Setenv(name, "test-provider-auth")
			}
			if _, err := ListConversionModels(context.Background(), agent); err != nil {
				t.Fatal("model discovery did not preserve the provider-only environment", err)
			}
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", filepath.Join(t.TempDir(), "arguments.json"))
			if _, err := AgentDraftModel(context.Background(), agent, "Untrusted document"); err != nil {
				t.Fatal("draft launcher did not preserve the provider-only environment", err)
			}
			t.Setenv("OBSTUDIO_TEST_REVIEW_OUTPUT", `{"reviews":[{"id":"G-PRIVACY","status":"concern","reason":"The header reaches the logger","evidence":[{"path":"app.py","line":2,"quote":"logger.info(request.headers['Authorization'])"}]}]}`)
			if result := ReviewGuidance(context.Background(), root, items, bindings, agent, nil); result[0].Status != "concern" {
				t.Fatal("review launcher did not preserve provider authentication", result)
			}
		})
	}
}

func TestConversionModelDiscoveryFailureAndCancellation(t *testing.T) {
	installModelTestAgent(t, "claude")
	if _, err := ListConversionModels(context.Background(), "codex"); err == nil {
		t.Fatal("missing agent accepted")
	}
	if _, err := ListConversionModels(context.Background(), "claude-code"); err != nil {
		t.Fatal("another agent failure prevented Claude discovery", err)
	}
	t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "empty")
	if _, err := ListConversionModels(context.Background(), "claude-code"); err == nil {
		t.Fatal("empty catalog accepted")
	}
	t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ListConversionModels(ctx, "claude-code"); err == nil || time.Since(start) > 2*time.Second {
		t.Fatal("discovery cancellation not bounded", err)
	}
	if _, err := ListConversionModels(context.Background(), "other"); err == nil {
		t.Fatal("unknown agent accepted")
	}
}

func TestCodexModelsWithOptionalGatewayAPI(t *testing.T) {
	installModelTestAgent(t, "codex")
	t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "unsupported-gateway")
	catalog, err := ListConversionModels(context.Background(), "codex")
	if err != nil || len(catalog.Models) != 1 || catalog.Models[0].ID != "other" {
		t.Fatal("unsupported optional gateway API prevented model discovery", catalog, err)
	}
	t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "gateway-error")
	if _, err := ListConversionModels(context.Background(), "codex"); err == nil {
		t.Fatal("gateway failure was ignored")
	}
	t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "auth")
	if _, err := ListConversionModels(context.Background(), "codex"); err == nil || !strings.Contains(err.Error(), "sign in") {
		t.Fatal("required gateway sign-in was ignored", err)
	}
}

func TestExplicitConversionModelArgumentsAndDefault(t *testing.T) {
	for _, test := range []struct{ agent, binary string }{{"codex", "codex"}, {"claude-code", "claude"}} {
		t.Run(test.agent, func(t *testing.T) {
			installModelTestAgent(t, test.binary)
			marker := filepath.Join(t.TempDir(), "args.json")
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
			for _, model := range []string{"", "selected-model"} {
				ctx, err := WithConversionModel(context.Background(), model)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := AgentDraftModel(ctx, test.agent, "test prompt"); err != nil {
					t.Fatal(err)
				}
				data, _ := os.ReadFile(marker)
				var args []string
				_ = json.Unmarshal(data, &args)
				found := false
				structured := false
				effort := false
				for i, arg := range args {
					if strings.HasPrefix(arg, "model_reasoning_effort=") {
						effort = true
					}
					if arg == "--model" {
						found = true
						if i+1 >= len(args) || args[i+1] != model {
							t.Fatal(args)
						}
					}
					if arg == "--json-schema" && i+1 < len(args) && args[i+1] == claudeDraftOutputSchema {
						structured = true
					}
					if test.agent == "claude-code" && arg == "--output-format" && (i+1 >= len(args) || args[i+1] != "json") {
						t.Fatal("Claude conversion did not request a JSON result", args)
					}
				}
				if effort {
					t.Fatal("conversion overrode the agent effort without a selection", args)
				}
				if test.agent == "claude-code" && !structured {
					t.Fatal("Claude conversion did not request structured output", args)
				}
				if found != (model != "") {
					t.Fatal("default overridden or explicit choice lost", args)
				}
			}
		})
	}
	for _, invalid := range []string{"--bad", "has space", "bad\nmodel", strings.Repeat("x", 257)} {
		if _, err := WithConversionModel(context.Background(), invalid); err == nil {
			t.Fatal("invalid model accepted", invalid)
		}
	}
}

func TestUnavailableSelectedRuntimeDoesNotAffectOtherAgents(t *testing.T) {
	installModelTestAgent(t, "claude")
	t.Setenv("OBSTUDIO_CODEX_PATH", filepath.Join(t.TempDir(), "unavailable-codex"))
	if _, err := ListConversionModels(context.Background(), "codex"); err == nil {
		t.Fatal("unavailable selected runtime was ignored")
	}
	if _, err := AgentDraftModel(context.Background(), "codex", "test"); err == nil || err.Error() != "agent_unavailable" {
		t.Fatal("unavailable runtime did not produce an actionable conversion error", err)
	}
	if _, err := ListConversionModels(context.Background(), "claude-code"); err != nil {
		t.Fatal("unavailable Codex runtime prevented Claude discovery", err)
	}
}

func TestClaudeIntentKeepsSelectedModelAndUsesIntentSchema(t *testing.T) {
	installModelTestAgent(t, "claude")
	marker := filepath.Join(t.TempDir(), "args.json")
	t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
	ctx, err := WithConversionModel(context.Background(), "chosen-intent-model")
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, conversionIntentOutputKey{}, true)
	if _, err = AgentDraftModel(ctx, "claude-code", "Classify document purpose"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(marker)
	var args []string
	_ = json.Unmarshal(raw, &args)
	model, schema := "", ""
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--model":
			model = args[i+1]
		case "--json-schema":
			schema = args[i+1]
		}
	}
	if model != "chosen-intent-model" || schema != claudeIntentOutputSchema {
		t.Fatal("intent lost its model or schema", model, schema)
	}
}

func TestConversionEffortMetadataAndArguments(t *testing.T) {
	for _, test := range []struct{ agent, binary string }{{"codex", "codex"}, {"claude-code", "claude"}} {
		t.Run(test.agent, func(t *testing.T) {
			installModelTestAgent(t, test.binary)
			catalog, err := ListConversionModels(context.Background(), test.agent)
			if err != nil || len(catalog.Models) != 1 || len(catalog.Models[0].Efforts) != 2 || catalog.Models[0].Efforts[1].ID != "high" {
				t.Fatal(catalog, err)
			}
			if test.agent == "codex" && catalog.Models[0].DefaultEffort != "high" {
				t.Fatal(catalog)
			}
			marker := filepath.Join(t.TempDir(), "args.json")
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
			for _, effort := range []string{"", "low", "high", "xhigh"} {
				ctx, err := WithConversionEffort(context.Background(), effort)
				if err != nil || ConversionEffort(ctx) != effort {
					t.Fatal(ctx, err)
				}
				ctx = context.WithValue(ctx, conversionIntentOutputKey{}, true)
				if _, err := AgentDraftModel(ctx, test.agent, "Classify the document"); err != nil {
					t.Fatal(err)
				}
				raw, _ := os.ReadFile(marker)
				var args []string
				if json.Unmarshal(raw, &args) != nil {
					t.Fatal(string(raw))
				}
				found := false
				for i, arg := range args {
					if test.agent == "claude-code" && arg == "--effort" {
						found = true
						if i+1 >= len(args) || args[i+1] != effort {
							t.Fatal(args)
						}
					}
					if test.agent == "codex" && strings.HasPrefix(arg, "model_reasoning_effort=") {
						found = true
						if arg != `model_reasoning_effort="`+effort+`"` {
							t.Fatal(args)
						}
					}
				}
				if found != (effort != "") {
					t.Fatal("effort was lost or forced when not selected", effort, args)
				}
			}
		})
	}
	for _, effort := range []string{"--bad", "1high", "High", "has space", "bad\nvalue", `high"`, strings.Repeat("a", 33)} {
		if _, err := WithConversionEffort(context.Background(), effort); err == nil {
			t.Fatal("invalid effort accepted", effort)
		}
	}
}

func TestCodexModelDiscoveryRejectsEmptyOrMalformedRepliesPromptly(t *testing.T) {
	for _, mode := range []string{"empty", "malformed-config", "malformed-models"} {
		t.Run(mode, func(t *testing.T) {
			installModelTestAgent(t, "codex")
			t.Setenv("OBSTUDIO_TEST_MODEL_MODE", mode)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			_, err := ListConversionModels(ctx, "codex")
			if err == nil || strings.Contains(err.Error(), "did not finish") || ctx.Err() != nil || time.Since(start) > time.Second {
				t.Fatalf("invalid reply waited for cancellation: %v (%v)", err, time.Since(start))
			}
		})
	}
}

func TestConversionRefinementUsesNativeStructuredOutputForBothAgents(t *testing.T) {
	for _, agent := range []string{"codex", "claude-code"} {
		t.Run(agent, func(t *testing.T) {
			binary := "codex"
			if agent == "claude-code" {
				binary = "claude"
			}
			installModelTestAgent(t, binary)
			marker := filepath.Join(t.TempDir(), "args.json")
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
			schema := conversionReviewSchema()
			ctx := context.WithValue(context.Background(), conversionResponseSchemaKey{}, schema)
			if _, err := AgentDraftModel(ctx, agent, "Review the source"); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(marker)
			var args []string
			_ = json.Unmarshal(raw, &args)
			if agent == "codex" {
				data, err := os.ReadFile(marker + ".schema")
				if err != nil || string(data) != schema {
					t.Fatal("Codex did not receive the response schema", err)
				}
			} else if !strings.Contains(strings.Join(args, " "), "--json-schema "+schema) {
				t.Fatal("Claude lost the review schema", args)
			}
		})
	}
}

func TestConversionReportsUnavailableModelsWithoutLeakingDiagnostics(t *testing.T) {
	for _, message := range []string{`{"code":"model_not_found"}`, `{"subreason":"model_not_in_accessible_catalog"}`} {
		diagnostics := &boundedDiagnostics{}
		_, _ = diagnostics.Write([]byte(message))
		if diagnostics.category() != "model_unavailable" {
			t.Fatal("unavailable model was reported as a generic process error")
		}
		if reason := conversionFailureReason("agent_failed:" + diagnostics.category()); !strings.Contains(reason, "cannot use this model") || strings.Contains(reason, message) {
			t.Fatalf("missing bounded actionable feedback: %s", reason)
		}
	}
}

func TestClaudeEffortMetadataDoesNotGuessCapabilities(t *testing.T) {
	catalog := ConversionModelCatalog{}
	err := decodeClaudeModels([]byte(`{"models":[{"value":"legacy","displayName":"Legacy"},{"value":"unsupported","displayName":"Unsupported","supportsEffort":false,"supportedEffortLevels":["high"]},{"value":"thinking","displayName":"Thinking","supportsEffort":true,"supportedEffortLevels":["xhigh"]}]}`), &catalog)
	if err != nil || len(catalog.Models) != 3 {
		t.Fatal(catalog, err)
	}
	if len(catalog.Models[0].Efforts) != 0 || len(catalog.Models[1].Efforts) != 0 || len(catalog.Models[2].Efforts) != 1 || catalog.Models[2].Efforts[0].Name != "Extra high" {
		t.Fatal(catalog)
	}
	if err := ValidateSourceConfig(SourceConfig{Mode: "local", Effort: "high"}); err == nil {
		t.Fatal("local rules accepted conversion settings")
	}
}

func TestSelectedAgentRuntimeUsedForModelsConversionAndCISkills(t *testing.T) {
	for _, test := range []struct{ agent, binary string }{{"codex", "codex"}, {"claude-code", "claude"}} {
		t.Run(test.agent, func(t *testing.T) {
			t.Setenv("CODEX_HOME", t.TempDir())
			originalPath := os.Getenv("PATH")
			installModelTestAgent(t, test.binary)
			executable := filepath.Join(os.Getenv("PATH"), test.binary)
			t.Setenv("OBSTUDIO_"+strings.ToUpper(test.binary)+"_PATH", executable)
			shadow := t.TempDir()
			if err := os.WriteFile(filepath.Join(shadow, test.binary), []byte("#!/bin/sh\nexit 91\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", shadow+string(os.PathListSeparator)+originalPath)
			catalog, err := ListConversionModels(context.Background(), test.agent)
			if err != nil || len(catalog.Models) == 0 {
				t.Fatal("selected runtime was not used for discovery", catalog, err)
			}
			marker := filepath.Join(t.TempDir(), "args.json")
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
			ctx, err := WithConversionModel(context.Background(), "chosen-model")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := AgentDraftModel(ctx, test.agent, "conversion input"); err != nil {
				t.Fatal("selected runtime was not used for conversion", err)
			}
			data, err := os.ReadFile(marker)
			if err != nil || !strings.Contains(string(data), "chosen-model") {
				t.Fatal("selected model was not passed to the selected runtime", string(data), err)
			}
			workspace := t.TempDir()
			report := filepath.Join(workspace, "audit.md")
			t.Setenv("OBSTUDIO_TEST_CI_SKILL_RESULT", "1")
			t.Setenv("OBSTUDIO_TEST_MODEL_MODE", "conversion-mcp")
			request := ciSkillTestRequest(t, workspace)
			request.Report = report
			if result, err := RunCISkill(context.Background(), workspace, test.agent, nil, request); err != nil || result.Status != "COMPLETE" {
				t.Fatal("selected runtime was not used for CI skills", result, err)
			}
			if test.agent == "codex" {
				raw, err := os.ReadFile(marker)
				var args []string
				if err != nil || json.Unmarshal(raw, &args) != nil ||
					!slices.Contains(args, "mcp_servers.fixture.enabled=false") ||
					!slices.Contains(args, `mcp_servers.obstudio_ci.enabled_tools=["read","search"]`) {
					t.Fatalf("CI did not disable configured MCP and allow its own tools: %v", err)
				}
			}
		})
	}
}

func TestCodexConversionVerifiesMCPBeforeSendingDocument(t *testing.T) {
	for _, mode := range []string{"conversion-mcp", "conversion-managed-mcp", "conversion-pinned-apps", "malformed-config"} {
		t.Run(mode, func(t *testing.T) {
			installModelTestAgent(t, "codex")
			t.Setenv("OBSTUDIO_TEST_MODEL_MODE", mode)
			marker := filepath.Join(t.TempDir(), "inference-args.json")
			t.Setenv("OBSTUDIO_TEST_MODEL_ARGS", marker)
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("sentinel that is not TOML"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := AgentDraftModel(context.Background(), "codex", "synthetic document")
			if mode == "conversion-mcp" {
				data, readErr := os.ReadFile(marker)
				if err != nil || readErr != nil || !strings.Contains(string(data), "mcp_servers.fixture.enabled=false") {
					t.Fatalf("conversion did not use the verified override: %v, %v", err, readErr)
				}
				return
			}
			if !errors.Is(err, errConversionMCPIsolation) {
				t.Fatalf("missing isolation failure: %v", err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("conversion process started before the MCP check passed: %v", err)
			}
		})
	}
}
