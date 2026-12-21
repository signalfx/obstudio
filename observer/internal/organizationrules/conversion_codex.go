package organizationrules

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"time"
)

const conversionMCPIsolationStatus = "agent_failed:mcp_isolation"
const conversionMCPIsolationReason = "Studio could not disable MCP for the selected coding agent. Check the agent's MCP policy or choose another agent."

var errConversionMCPIsolation = errors.New(conversionMCPIsolationStatus)
var conversionMCPServerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var codexConversionDisabledFeatures = []string{
	"shell_tool", "plugins", "remote_plugin", "apps", "hooks", "multi_agent",
}

func codexConversionBaseOptions() []string {
	options := make([]string, 0, 2*len(codexConversionDisabledFeatures)+2)
	for _, feature := range codexConversionDisabledFeatures {
		options = append(options, "-c", "features."+feature+"=false")
	}
	return append(options, "-c", `web_search="disabled"`)
}

func codexConversionToolOptions(parent context.Context, directory string, environment []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	options := codexConversionBaseOptions()
	servers, err := codexConversionMCPServers(ctx, directory, options, environment)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return options, nil
	}
	for _, name := range servers {
		options = append(options, "-c", "mcp_servers."+name+".enabled=false")
	}
	// Managed policy can take precedence over CLI overrides. Check the effective
	// result before starting a session or supplying the document.
	remaining, err := codexConversionMCPServers(ctx, directory, options, environment)
	if err != nil {
		return nil, err
	}
	if len(remaining) > 0 {
		return nil, errConversionMCPIsolation
	}
	return options, nil
}

func codexConversionMCPServers(ctx context.Context, directory string, options, environment []string) ([]string, error) {
	cmd := exec.CommandContext(ctx, codingAgentExecutable("codex"), append([]string{"app-server", "--stdio"}, options...)...)
	cmd.Dir = directory
	cmd.Env = environment
	diagnostics := &boundedDiagnostics{}
	cmd.Stderr = diagnostics
	boundConversionProcess(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, errConversionMCPIsolation
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errConversionMCPIsolation
	}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return nil, errors.New("agent_unavailable")
		}
		return nil, codexConversionProbeFailure(ctx, diagnostics)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Cancel()
			_ = cmd.Wait()
		}
	}()
	failedHandshake := func() error {
		_ = input.Close()
		_ = cmd.Wait()
		waited = true
		return codexConversionProbeFailure(ctx, diagnostics)
	}

	send := json.NewEncoder(input).Encode
	if send(map[string]any{"id": 1, "method": "initialize", "params": map[string]any{
		"clientInfo": map[string]string{"name": "obstudio_conversion", "version": "1"},
	}}) != nil {
		return nil, failedHandshake()
	}
	decoder := bufio.NewScanner(io.LimitReader(output, 2*MaxDocumentBytes))
	decoder.Buffer(make([]byte, 4096), MaxDocumentBytes)
	var servers []string
	configChecked, requirementsChecked := false, false
	for decoder.Scan() {
		var response struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct{}       `json:"error"`
		}
		if json.Unmarshal(decoder.Bytes(), &response) != nil {
			return nil, errConversionMCPIsolation
		}
		if response.Error != nil && (response.ID >= 1 && response.ID <= 3) {
			return nil, errConversionMCPIsolation
		}
		switch response.ID {
		case 1:
			if send(map[string]any{"method": "initialized"}) != nil ||
				send(map[string]any{"id": 2, "method": "config/read", "params": map[string]any{"includeLayers": false}}) != nil ||
				send(map[string]any{"id": 3, "method": "configRequirements/read"}) != nil {
				return nil, failedHandshake()
			}
		case 2:
			servers, err = enabledCodexConversionMCPServers(response.Result)
			if err != nil {
				return nil, err
			}
			configChecked = true
		case 3:
			if !codexConversionRequirementsAllowIsolation(response.Result) {
				return nil, errConversionMCPIsolation
			}
			requirementsChecked = true
		}
		if configChecked && requirementsChecked {
			return servers, nil
		}
	}
	// A read limit or protocol failure can leave the server waiting for input.
	if decoder.Err() != nil {
		return nil, codexConversionProbeFailure(ctx, &boundedDiagnostics{})
	}
	return nil, failedHandshake()
}

func enabledCodexConversionMCPServers(result []byte) ([]string, error) {
	var response struct {
		Config *struct {
			Features map[string]json.RawMessage `json:"features"`
			Servers  map[string]*struct {
				Enabled *bool `json:"enabled"`
			} `json:"mcp_servers"`
		} `json:"config"`
	}
	if json.Unmarshal(result, &response) != nil || response.Config == nil {
		return nil, errConversionMCPIsolation
	}
	for _, feature := range codexConversionDisabledFeatures {
		if flag, present := response.Config.Features[feature]; present && string(flag) != "false" {
			return nil, errConversionMCPIsolation
		}
	}
	servers := make([]string, 0, len(response.Config.Servers))
	for name, server := range response.Config.Servers {
		if server == nil {
			return nil, errConversionMCPIsolation
		}
		if server.Enabled != nil && !*server.Enabled {
			continue
		}
		if !conversionMCPServerName.MatchString(name) {
			return nil, errConversionMCPIsolation
		}
		servers = append(servers, name)
	}
	slices.Sort(servers)
	return servers, nil
}

func codexConversionRequirementsAllowIsolation(result []byte) bool {
	var response struct {
		Requirements json.RawMessage `json:"requirements"`
	}
	if json.Unmarshal(result, &response) != nil || len(response.Requirements) == 0 {
		return false
	}
	var requirements struct {
		FeatureRequirements   map[string]bool `json:"featureRequirements"`
		AllowedWebSearchModes []string        `json:"allowedWebSearchModes"`
	}
	if json.Unmarshal(response.Requirements, &requirements) != nil {
		return false
	}
	for _, feature := range codexConversionDisabledFeatures {
		if requirements.FeatureRequirements[feature] {
			return false
		}
	}
	return requirements.AllowedWebSearchModes == nil || slices.Contains(requirements.AllowedWebSearchModes, "disabled")
}

func codexConversionProbeFailure(ctx context.Context, diagnostics *boundedDiagnostics) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("agent_deadline")
	}
	if ctx.Err() != nil {
		return errors.New("agent_canceled")
	}
	if diagnostics.category() == "auth" {
		return errors.New("agent_failed:auth")
	}
	return errConversionMCPIsolation
}
