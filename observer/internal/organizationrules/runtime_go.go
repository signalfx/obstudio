package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Local verification builds the audited Go source itself. A supplied old
// executable cannot stand in for the code described by the audit inventory.
func prepareGoApplication(parent context.Context, directory string, app ApplicationInput, config RuntimeConfig) (ApplicationInput, func(), error) {
	if config.Isolation == "container" {
		return prepareContainerGoApplication(parent, directory, app, config)
	}
	noop := func() {}
	if app.GoPackage == "" {
		return app, noop, errors.New("local runtime requires goPackage build inputs; prebuilt commands cannot prove the audited source")
	}
	if !validGoBuildPackage(app.GoPackage) {
		return app, noop, errors.New("goPackage must be . or a relative package inside the audited application")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return app, noop, err
	}
	info, err := root.Stat(app.GoPackage)
	root.Close()
	if err != nil || !info.IsDir() {
		return app, noop, errors.New("Go package is unavailable inside the audited application")
	}
	tool := config.GoBinary
	if tool == "" {
		tool, err = exec.LookPath("go")
		if err != nil {
			return app, noop, errors.New("Go toolchain unavailable; configure goBinary or add Go to PATH")
		}
	}
	temporaryParent := ""
	if execution, ok := parent.Value(goBuildExecutionKey{}).(*goBuildExecution); ok {
		temporaryParent = execution.temporary
	}
	temporary, err := os.MkdirTemp(temporaryParent, "obstudio-go-application-*")
	if err != nil {
		return app, noop, err
	}
	cleanup := func() { os.RemoveAll(temporary) }
	binary := filepath.Join(temporary, "application")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(config.TimeoutSeconds)*time.Second)
	defer cancel()
	environment, err := auditedGoEnvironment(ctx, tool)
	if err != nil {
		cleanup()
		return app, noop, err
	}
	if err := validateGoBuildInputs(ctx, tool, directory, app.GoPackage, environment); err != nil {
		cleanup()
		return app, noop, err
	}
	command := auditedGoCommand(ctx, tool, directory, environment, "build", "-mod="+auditedModuleMode(directory), "-o", binary, app.GoPackage)
	output := &boundedOutput{limit: 64 << 10}
	command.Stdout = output
	command.Stderr = output
	if err := command.Run(); err != nil {
		cleanup()
		if ctx.Err() != nil {
			return app, noop, errors.New("audited Go application build timed out or was interrupted")
		}
		return app, noop, fmt.Errorf("audited Go application build failed (%v): %s", err, redactGoDiagnostic(output.String(), environment))
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		cleanup()
		return app, noop, err
	}
	arguments := []string{}
	if len(app.Command) > 1 {
		arguments = app.Command[1:]
	}
	app.Command = append([]string{binary}, arguments...)
	app.artifact = Digest(data)
	return app, cleanup, nil
}

// Build selection cannot depend on ambient flags, workspace discovery or Go's
// per-user environment file. The audited module still supplies dependency sums.
func auditedGoEnvironment(ctx context.Context, tool string) ([]string, error) {
	selectors := map[string]bool{"GOFLAGS": true, "GOWORK": true, "GOTOOLCHAIN": true, "GOOS": true, "GOARCH": true, "GOEXPERIMENT": true, "GOROOT": true, "GO111MODULE": true, "CGO_ENABLED": true, "CGO_CFLAGS": true, "CGO_CPPFLAGS": true, "CGO_CXXFLAGS": true, "CGO_FFLAGS": true, "CGO_LDFLAGS": true, "GO386": true, "GOAMD64": true, "GOARM": true, "GOARM64": true, "GOMIPS": true, "GOMIPS64": true, "GOPPC64": true, "GORISCV64": true, "GOWASM": true, "GOFIPS140": true}
	transport := []string{"GOPROXY", "GOPRIVATE", "GONOPROXY", "GONOSUMDB", "GOSUMDB", "GOVCS", "GOAUTH", "GOINSECURE", "GOPATH", "GOMODCACHE", "GOCACHE", "GOCACHEPROG"}
	environment := []string{}
	filtered, err := rulesChildEnvironment("", os.Environ())
	if err != nil {
		return nil, err
	}
	for _, entry := range filtered {
		name, _, _ := strings.Cut(entry, "=")
		if !selectors[strings.ToUpper(name)] {
			environment = append(environment, entry)
		}
	}
	fixed := []string{"GOFLAGS= ", "GOWORK=off", "GOTOOLCHAIN=local", "GOOS=" + runtime.GOOS, "GOARCH=" + runtime.GOARCH, "GOEXPERIMENT=", "GO111MODULE=on", "CGO_ENABLED=0"}
	query := auditedGoCommand(ctx, tool, os.TempDir(), append(append([]string{}, environment...), fixed...), append([]string{"env", "-json"}, transport...)...)
	output := &boundedOutput{limit: 1 << 20}
	query.Stdout = output
	query.Stderr = &boundedOutput{limit: 64 << 10}
	if err := query.Run(); err != nil {
		return nil, errors.New("read Go dependency routing configuration failed; inspect the selected Go installation")
	}
	values := map[string]string{}
	if json.Unmarshal(output.Bytes(), &values) != nil {
		return nil, errors.New("selected Go installation returned invalid dependency routing configuration")
	}
	blocked := map[string]bool{"GOENV": true}
	for name := range selectors {
		blocked[name] = true
	}
	for _, name := range transport {
		blocked[name] = true
	}
	result := []string{}
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if !blocked[strings.ToUpper(name)] {
			result = append(result, entry)
		}
	}
	result = append(result, fixed...)
	result = append(result, "GOENV=off")
	for _, name := range transport {
		result = append(result, name+"="+values[name])
	}
	return result, nil
}

func redactGoDiagnostic(message string, environment []string) string {
	for _, entry := range environment {
		name, value, _ := strings.Cut(entry, "=")
		if name != "GOPROXY" && name != "GOSUMDB" && name != "GOAUTH" && name != "GOCACHEPROG" {
			continue
		}
		for _, route := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' || r == ' ' }) {
			parsed, err := url.Parse(route)
			if err == nil && parsed.Scheme != "" && (parsed.User != nil || parsed.RawQuery != "") {
				return "Go tool diagnostics omitted because dependency routing contains credentials"
			}
		}
	}
	return strings.TrimSpace(message)
}

type goBuildModule struct {
	Dir     string
	GoMod   string
	Version string
	Replace *goBuildModule
}

type goBuildPackage struct {
	Dir                                                                                                                 string
	Standard                                                                                                            bool
	Module                                                                                                              *goBuildModule
	GoFiles, CgoFiles, CFiles, CXXFiles, MFiles, HFiles, FFiles, SFiles, SwigFiles, SwigCXXFiles, SysoFiles, EmbedFiles []string
}

func validateGoBuildInputs(ctx context.Context, tool, directory, target string, environment []string) error {
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	files, _, err := EvidenceSource(ctx, directory)
	if err != nil {
		return fmt.Errorf("read audited build inventory: %w", err)
	}
	inventory := map[string]bool{}
	for _, file := range files {
		inventory[filepath.ToSlash(file.Path)] = true
	}
	if !inventory["go.mod"] {
		return errors.New("audited application must contain an inventoried go.mod at its root")
	}
	if auditedModuleMode(directory) == "vendor" && !inventory["vendor/modules.txt"] {
		return errors.New("vendor module manifest is absent from audited inventory")
	}

	run := func(args ...string) ([]byte, error) {
		command := auditedGoCommand(ctx, tool, root, environment, args...)
		output := &boundedOutput{limit: 16 << 20}
		diagnostic := &boundedOutput{limit: 64 << 10}
		command.Stdout = output
		command.Stderr = diagnostic
		if err := command.Run(); err != nil {
			return nil, fmt.Errorf("inspect audited Go build inputs: %w: %s", err, redactGoDiagnostic(diagnostic.String(), environment))
		}
		return output.Bytes(), nil
	}
	cacheBytes, err := run("env", "GOMODCACHE")
	if err != nil {
		return err
	}
	moduleCache := strings.TrimSpace(string(cacheBytes))
	if actual, e := filepath.EvalSymlinks(moduleCache); e == nil {
		moduleCache = actual
	}
	within := func(base, path string) bool {
		relative, err := filepath.Rel(base, path)
		return err == nil && filepath.IsLocal(relative)
	}
	validateLocalInput := func(path string) error {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !within(root, resolved) {
			return fmt.Errorf("Go build input escapes audited source: %s", path)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		resolvedRelative, err := filepath.Rel(root, resolved)
		if err != nil {
			return err
		}
		if excludedSourcePath(filepath.ToSlash(resolvedRelative)) || (!inventory[filepath.ToSlash(relative)] && !inventory[filepath.ToSlash(resolvedRelative)]) {
			return fmt.Errorf("Go build input is absent from audited inventory: %s", relative)
		}
		return nil
	}
	data, err := run("list", "-deps", "-json", "-mod="+auditedModuleMode(directory), target)
	if err != nil {
		return fmt.Errorf("Go build input inspection failed (CGO_ENABLED=0): %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var pkg goBuildPackage
		if err := decoder.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("decode audited Go build inputs: %w", err)
		}
		if pkg.Standard {
			continue
		}
		localReplace := pkg.Module != nil && pkg.Module.Replace != nil && pkg.Module.Replace.Version == ""
		if execution, ok := ctx.Value(goBuildExecutionKey{}).(*goBuildExecution); ok && execution.containerCache && !localReplace && pkg.Module != nil && pkg.Module.Version != "" && within(moduleCache, filepath.Clean(pkg.Dir)) {
			continue
		}
		actual, err := filepath.EvalSymlinks(pkg.Dir)
		if err != nil {
			return err
		}
		if !localReplace && pkg.Module != nil && pkg.Module.Version != "" && within(moduleCache, actual) {
			continue
		}
		if !within(root, actual) {
			return fmt.Errorf("Go build dependency is outside audited source: %s", pkg.Dir)
		}
		vendored := pkg.Module != nil && pkg.Module.Version != "" && !localReplace && within(filepath.Join(root, "vendor"), actual)
		if len(pkg.CgoFiles)+len(pkg.CFiles)+len(pkg.CXXFiles)+len(pkg.MFiles)+len(pkg.FFiles)+len(pkg.SwigFiles)+len(pkg.SwigCXXFiles)+len(pkg.SysoFiles) > 0 || len(pkg.SFiles) > 0 && !vendored {
			return fmt.Errorf("local assembly or native inputs require a separately bound build and are unsupported by the Go runtime verifier: %s", pkg.Dir)
		}
		if len(pkg.SFiles) > 0 {
			goRoot, err := run("env", "GOROOT")
			if err != nil {
				return err
			}
			compilerHeader := func(name string) bool {
				if execution, ok := ctx.Value(goBuildExecutionKey{}).(*goBuildExecution); ok && execution.containerCache {
					return true // The selected compiler resolves its own standard headers during the build.
				}
				info, err := os.Stat(filepath.Join(strings.TrimSpace(string(goRoot)), "pkg", "include", name))
				return err == nil && info.Mode().IsRegular()
			}
			seen := map[string]bool{}
			for _, name := range pkg.SFiles {
				if err := validateVendoredAssemblyIncludes(filepath.Join(pkg.Dir, name), pkg.Dir, seen, validateLocalInput, compilerHeader); err != nil {
					return err
				}
			}
		}
		inputs := [][]string{pkg.GoFiles, pkg.CgoFiles, pkg.CFiles, pkg.CXXFiles, pkg.MFiles, pkg.HFiles, pkg.FFiles, pkg.SFiles, pkg.SwigFiles, pkg.SwigCXXFiles, pkg.SysoFiles, pkg.EmbedFiles}
		for _, group := range inputs {
			for _, name := range group {
				if err := validateLocalInput(filepath.Join(pkg.Dir, name)); err != nil {
					return err
				}
			}
		}

		if pkg.Module != nil && pkg.Module.GoMod != "" {
			for _, moduleInput := range []string{pkg.Module.GoMod, filepath.Join(filepath.Dir(pkg.Module.GoMod), "go.sum")} {
				if _, err := os.Stat(moduleInput); errors.Is(err, os.ErrNotExist) {
					continue
				} else if err != nil {
					return err
				}
				if err := validateLocalInput(moduleInput); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateVendoredAssemblyIncludes(path, packageDir string, seen map[string]bool, validate func(string) error, compilerHeader func(string) bool) error {
	path = filepath.Clean(path)
	if err := validate(path); err != nil {
		return err
	}
	identity, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if seen[identity] {
		return nil
	}
	if len(seen) >= 4096 {
		return errors.New("vendored assembly includes more than 4096 header files")
	}
	seen[identity] = true
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			continue
		}
		directive := strings.TrimSpace(strings.TrimPrefix(line, "#"))
		if !strings.HasPrefix(directive, "include") || len(directive) > 7 && directive[7] != ' ' && directive[7] != '\t' {
			continue
		}
		literal, err := strconv.QuotedPrefix(strings.TrimSpace(directive[7:]))
		if err != nil || !strings.HasPrefix(literal, `"`) {
			return fmt.Errorf("vendored assembly requires a literal header path: %s", path)
		}
		name, err := strconv.Unquote(literal)
		if err != nil {
			return err
		}
		candidates := []string{filepath.Join(filepath.Dir(path), name), filepath.Join(packageDir, name)}
		if filepath.IsAbs(name) {
			candidates = []string{name}
		}
		found := false
		for _, candidate := range candidates {
			if _, err := os.Stat(candidate); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			if err := validateVendoredAssemblyIncludes(candidate, packageDir, seen, validate, compilerHeader); err != nil {
				return err
			}
			found = true
		}
		if !found {
			if name == "go_asm.h" {
				continue // Generated by the selected Go compiler from inventoried Go files.
			}
			if filepath.IsLocal(name) && filepath.Base(name) == name && compilerHeader(name) {
				continue
			}
			return fmt.Errorf("vendored assembly header is unavailable in audited source: %s", name)
		}
	}
	return nil
}

func auditedModuleMode(directory string) string {
	if info, err := os.Stat(filepath.Join(directory, "vendor", "modules.txt")); err == nil && info.Mode().IsRegular() {
		return "vendor"
	}
	return "readonly"
}

func validGoBuildPackage(name string) bool {
	return name == "." || strings.HasPrefix(name, "./") && !strings.Contains(name, "..") && !strings.ContainsAny(name, "\x00\r\n")
}
