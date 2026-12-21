package organizationrules

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

type conversionModelKey struct{}

type conversionEffortKey struct{}

func WithConversionModel(ctx context.Context, model string) (context.Context, error) {
	if err := validateConversionModel(model); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, conversionModelKey{}, model), nil
}

func ConversionModel(ctx context.Context) string {
	model, _ := ctx.Value(conversionModelKey{}).(string)
	return model
}

func WithConversionEffort(ctx context.Context, effort string) (context.Context, error) {
	if err := validateConversionEffort(effort); err != nil {
		return nil, err
	}
	return context.WithValue(ctx, conversionEffortKey{}, effort), nil
}

func ConversionEffort(ctx context.Context) string {
	effort, _ := ctx.Value(conversionEffortKey{}).(string)
	return effort
}

func validateConversionEffort(effort string) error {
	if len(effort) > 32 {
		return errors.New("choose a valid coding-agent effort")
	}
	for i, c := range effort {
		if c < 'a' || c > 'z' {
			if i == 0 || !(c >= '0' && c <= '9' || c == '_' || c == '-') {
				return errors.New("choose a valid coding-agent effort")
			}
		}
	}
	return nil
}

type ConversionEffortOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func validateConversionModel(model string) error {
	if len(model) > 256 || strings.HasPrefix(model, "-") || strings.IndexFunc(model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return errors.New("choose a valid coding-agent model")
	}
	return nil
}

type ConversionModelOption struct {
	ID            string                   `json:"id"`
	Name          string                   `json:"name"`
	Efforts       []ConversionEffortOption `json:"efforts,omitempty"`
	DefaultEffort string                   `json:"defaultEffort,omitempty"`
}

type ConversionModelCatalog struct {
	Agent            string                  `json:"agent"`
	DefaultModel     string                  `json:"defaultModel,omitempty"`
	DefaultAvailable *bool                   `json:"defaultAvailable,omitempty"`
	Models           []ConversionModelOption `json:"models"`
}

func ListConversionModels(ctx context.Context, agent string) (_ ConversionModelCatalog, discoveryErr error) {
	catalog := ConversionModelCatalog{Agent: agent, Models: []ConversionModelOption{}}
	if agent != "codex" && agent != "claude-code" {
		return catalog, errors.New("select Codex or Claude Code")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	directory, err := os.MkdirTemp("", "obstudio-models-*")
	if err != nil {
		return catalog, errors.New("cannot prepare coding-agent model discovery")
	}
	defer os.RemoveAll(directory)
	var cmd *exec.Cmd
	if agent == "codex" {
		cmd = exec.CommandContext(ctx, codingAgentExecutable("codex"),
			append([]string{"app-server", "--stdio"}, codexConversionBaseOptions()...)...)
	} else {
		args := append(claudeConversionArgs("stream-json"), "--input-format", "stream-json", "--verbose")
		cmd = exec.CommandContext(ctx, codingAgentExecutable("claude"), args...)
	}
	cmd.Dir = directory
	cmd.Env, err = conversionEnvironment(os.Environ())
	if err != nil {
		return catalog, err
	}
	diagnostics := &boundedDiagnostics{}
	cmd.Stderr = diagnostics
	boundConversionProcess(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		return catalog, errors.New("cannot start model discovery")
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return catalog, errors.New("cannot read coding-agent models")
	}
	if err = cmd.Start(); err != nil {
		_ = input.Close()
		return catalog, errors.New("the selected coding agent could not be started; check its installation")
	}
	waitForStartupError := false
	defer func() {
		interrupted := ctx.Err() != nil
		_ = input.Close()
		// Claude may close stdin before it writes a startup error. Let it exit
		// within the discovery deadline when the initial write fails.
		if !waitForStartupError {
			cancel()
		}
		_ = cmd.Wait()
		if waitForStartupError {
			interrupted = ctx.Err() != nil
		}
		if agent == "claude-code" && discoveryErr != nil && !interrupted {
			if option := rejectedClaudeOption(diagnostics.String(), cmd.Args); option != "" {
				discoveryErr = errors.New(option.reason())
			}
		}
	}()
	send := func(message any) error { return json.NewEncoder(input).Encode(message) }
	if agent == "codex" {
		err = send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{"clientInfo": map[string]string{"name": "obstudio_model_picker", "version": "1"}, "capabilities": map[string]any{"explicitGatewayOauth": true}}})
	} else {
		err = send(map[string]any{"type": "control_request", "request_id": "models", "request": map[string]any{"subtype": "initialize", "hooks": nil}})
	}
	if err != nil {
		waitForStartupError = agent == "claude-code"
		return catalog, errors.New("the coding agent stopped before listing models")
	}
	scanner := bufio.NewScanner(io.LimitReader(output, 2*MaxDocumentBytes))
	scanner.Buffer(make([]byte, 4096), MaxDocumentBytes)
	configured, listed := false, false
	provider := ""
	cursors := make(map[string]bool)
	for scanner.Scan() {
		var envelope struct {
			ID       int             `json:"id"`
			Type     string          `json:"type"`
			Result   json.RawMessage `json:"result"`
			Error    json.RawMessage `json:"error"`
			Response struct {
				Subtype   string          `json:"subtype"`
				RequestID string          `json:"request_id"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(scanner.Bytes(), &envelope) != nil {
			continue
		}
		if agent == "claude-code" {
			if envelope.Type != "control_response" || envelope.Response.RequestID != "models" {
				continue
			}
			if envelope.Response.Subtype != "success" {
				break
			}
			if err = decodeClaudeModels(envelope.Response.Response, &catalog); err != nil {
				return catalog, err
			}
			return catalog, nil
		}
		hasError := len(envelope.Error) > 0 && string(envelope.Error) != "null"
		if hasError {
			var rpcError struct {
				Code int `json:"code"`
			}
			// Older Codex versions can list models without the optional gateway API.
			if envelope.ID != 4 || json.Unmarshal(envelope.Error, &rpcError) != nil || rpcError.Code != -32601 {
				break
			}
		}
		switch envelope.ID {
		case 1:
			for _, message := range []any{
				map[string]any{"method": "initialized", "params": map[string]any{}},
				map[string]any{"id": 2, "method": "config/read", "params": map[string]any{"includeLayers": false}},
				map[string]any{"id": 4, "method": "account/gatewayOAuth/read", "params": map[string]any{}},
			} {
				if send(message) != nil {
					return catalog, errors.New("the coding agent stopped while listing models")
				}
			}
		case 2:
			var result struct {
				Config struct {
					Model    string `json:"model"`
					Provider string `json:"model_provider"`
				} `json:"config"`
			}
			if json.Unmarshal(envelope.Result, &result) != nil {
				return catalog, errors.New("the coding agent returned invalid model settings; retry model discovery")
			}
			catalog.DefaultModel, provider, configured = result.Config.Model, result.Config.Provider, true
		case 4:
			var gateway struct {
				Required bool   `json:"required"`
				Status   string `json:"status"`
			}
			if !hasError && (json.Unmarshal(envelope.Result, &gateway) != nil || gateway.Required && gateway.Status != "succeeded") {
				return catalog, errors.New("sign in through Codex and retry model discovery")
			}
			if send(map[string]any{"id": 3, "method": "model/list", "params": map[string]any{"limit": 100, "includeHidden": false}}) != nil {
				return catalog, errors.New("cannot request coding-agent models")
			}
		case 3:
			var page struct {
				Data []struct {
					Model   string `json:"model"`
					Name    string `json:"displayName"`
					Efforts []struct {
						Effort string `json:"reasoningEffort"`
					} `json:"supportedReasoningEfforts"`
					DefaultEffort string `json:"defaultReasoningEffort"`
				} `json:"data"`
				Cursor *string `json:"nextCursor"`
			}
			if json.Unmarshal(envelope.Result, &page) != nil {
				return catalog, errors.New("the coding agent returned an invalid model list; retry model discovery")
			}
			for _, item := range page.Data {
				efforts := make([]string, 0, len(item.Efforts))
				for _, effort := range item.Efforts {
					efforts = append(efforts, effort.Effort)
				}
				appendConversionModel(&catalog, item.Model, item.Name, efforts, item.DefaultEffort)
			}
			if page.Cursor != nil && *page.Cursor != "" {
				if cursors[*page.Cursor] || len(catalog.Models) >= 300 {
					return catalog, errors.New("the coding agent returned an incomplete model list; retry or use its default settings")
				}
				cursors[*page.Cursor] = true
				if send(map[string]any{"id": 3, "method": "model/list", "params": map[string]any{"cursor": *page.Cursor, "limit": 100, "includeHidden": false}}) != nil {
					return catalog, errors.New("cannot finish reading coding-agent models")
				}
			} else {
				if len(catalog.Models) == 0 {
					return catalog, errors.New("the coding agent did not return model choices; retry model discovery")
				}
				listed = true
			}
		}
		if configured && listed && len(catalog.Models) > 0 {
			if catalog.DefaultModel != "" && (provider == "" || provider == "openai") {
				available := false
				for _, option := range catalog.Models {
					available = available || option.ID == catalog.DefaultModel
				}
				catalog.DefaultAvailable = &available
			}
			return catalog, nil
		}
	}
	if ctx.Err() != nil {
		return catalog, errors.New("model discovery did not finish; retry or use the agent's default settings")
	}
	return catalog, errors.New("models could not be listed; retry or use the agent's default settings")
}

func appendConversionModel(catalog *ConversionModelCatalog, id, name string, efforts []string, defaultEffort string) {
	if id == "" || validateConversionModel(id) != nil || len(catalog.Models) >= 300 {
		return
	}
	for _, option := range catalog.Models {
		if option.ID == id {
			return
		}
	}
	if name == "" || len(name) > 160 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		name = id
	}
	option := ConversionModelOption{ID: id, Name: name}
	seen := map[string]bool{}
	for _, effort := range efforts {
		if effort == "" || seen[effort] || validateConversionEffort(effort) != nil || len(option.Efforts) >= 16 {
			continue
		}
		seen[effort] = true
		label := strings.ToUpper(effort[:1]) + effort[1:]
		if effort == "xhigh" {
			label = "Extra high"
		}
		option.Efforts = append(option.Efforts, ConversionEffortOption{ID: effort, Name: label})
		if effort == defaultEffort {
			option.DefaultEffort = effort
		}
	}
	catalog.Models = append(catalog.Models, option)
}

func decodeClaudeModels(raw []byte, catalog *ConversionModelCatalog) error {
	var response struct {
		Models []struct {
			Value          string   `json:"value"`
			Name           string   `json:"displayName"`
			SupportsEffort *bool    `json:"supportsEffort"`
			Efforts        []string `json:"supportedEffortLevels"`
		} `json:"models"`
	}
	if json.Unmarshal(raw, &response) != nil {
		return errors.New("Claude Code returned an invalid model list")
	}
	for _, option := range response.Models {
		if option.Value != "default" {
			if option.SupportsEffort != nil && !*option.SupportsEffort {
				option.Efforts = nil
			}
			appendConversionModel(catalog, option.Value, option.Name, option.Efforts, "")
		}
	}
	if len(catalog.Models) == 0 {
		return errors.New("Claude Code did not return model choices; use its default settings or update the agent")
	}
	return nil
}
