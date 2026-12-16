package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	goversion "go/version"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/scanner"
	"time"
	"unicode"
)

// Local verification builds the audited Go source itself. A supplied old
// executable cannot stand in for the code described by the audit inventory.
func prepareGoApplication(parent context.Context, directory string, app ApplicationInput, config RuntimeConfig) (ApplicationInput, func(), error) {
	return prepareGoApplicationWithInventory(parent, directory, app, config, nil)
}

func prepareGoApplicationWithInventory(parent context.Context, directory string, app ApplicationInput, config RuntimeConfig, files []EvidenceFile) (ApplicationInput, func(), error) {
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
	if err := validateGoBuildInventory(ctx, tool, directory, app.GoPackage, environment, files); err != nil {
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
	transport := strings.Fields("GOPROXY GOPRIVATE GONOPROXY GONOSUMDB GOSUMDB GOVCS GOAUTH GOINSECURE GOPATH GOMODCACHE GOCACHE GOCACHEPROG")
	base := strings.Fields("PATH HOME USER USERNAME LOGNAME USERPROFILE HOMEDRIVE HOMEPATH SYSTEMROOT SYSTEMDRIVE COMSPEC PATHEXT TEMP TMP TMPDIR LOCALAPPDATA APPDATA XDG_CACHE_HOME XDG_CONFIG_HOME XDG_DATA_HOME")
	auth := strings.Fields("HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY SSL_CERT_FILE SSL_CERT_DIR CURL_CA_BUNDLE NETRC SSH_AUTH_SOCK SSH_ASKPASS GIT_ASKPASS GIT_SSH GIT_SSH_COMMAND GIT_TERMINAL_PROMPT GIT_CONFIG_GLOBAL GIT_CONFIG_SYSTEM GIT_CONFIG_NOSYSTEM GIT_CONFIG_COUNT GIT_SSL_CAINFO GIT_SSL_CAPATH")
	// Preserve dependency access without passing application settings or unrelated credentials.
	environment, queryEnvironment := []string{}, []string{}
	filtered, err := rulesChildEnvironment("", os.Environ())
	if err != nil {
		return nil, err
	}
	for _, entry := range filtered {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		switch {
		case slices.Contains(base, name), slices.Contains(auth, name), indexedGitConfigVariable(name):
			environment = append(environment, entry)
		case name == "GOENV", slices.Contains(transport, name):
			queryEnvironment = append(queryEnvironment, entry)
		}
	}
	fixed := []string{"GOFLAGS= ", "GOWORK=off", "GOTOOLCHAIN=local", "GOOS=" + runtime.GOOS, "GOARCH=" + runtime.GOARCH, "GOEXPERIMENT=", "GO111MODULE=on", "CGO_ENABLED=0"}
	query := auditedGoCommand(ctx, tool, os.TempDir(), append(append(queryEnvironment, environment...), fixed...), append([]string{"env", "-json"}, transport...)...)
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
	result := append(environment, fixed...)
	result = append(result, "GOENV=off")
	for _, name := range transport {
		result = append(result, name+"="+values[name])
	}
	return result, nil
}

func indexedGitConfigVariable(name string) bool {
	for _, prefix := range []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"} {
		if index, ok := strings.CutPrefix(name, prefix); ok {
			_, err := strconv.ParseUint(index, 10, 32)
			return err == nil
		}
	}
	return false
}

func redactGoDiagnostic(message string, environment []string) string {
	for _, entry := range environment {
		name, value, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if indexedGitConfigVariable(name) && value != "" {
			if strings.Contains(message, value) || strings.Contains(value, "://") && strings.Contains(value, "@") {
				return "Go tool diagnostics omitted because they may include private Git configuration"
			}
		}
		proxy := name == "HTTP_PROXY" || name == "HTTPS_PROXY" || name == "ALL_PROXY"
		if !proxy && name != "GOPROXY" && name != "GOSUMDB" && name != "GOAUTH" && name != "GOCACHEPROG" {
			continue
		}
		for _, route := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' || r == ' ' }) {
			if proxy && !strings.Contains(route, "://") {
				route = "http://" + route
			}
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
	return validateGoBuildInventory(ctx, tool, directory, target, environment, nil)
}

func validateGoBuildInventory(ctx context.Context, tool, directory, target string, environment []string, files []EvidenceFile) error {
	root, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if files == nil {
		files, _, err = EvidenceSource(ctx, directory)
		if err != nil {
			return fmt.Errorf("read audited build inventory: %w", err)
		}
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

	execute := func(executable string, args ...string) ([]byte, error) {
		command := auditedGoCommand(ctx, executable, root, environment, args...)
		output := &boundedOutput{limit: 16 << 20}
		diagnostic := &boundedOutput{limit: 64 << 10}
		command.Stdout = output
		command.Stderr = diagnostic
		if err := command.Run(); err != nil {
			return nil, fmt.Errorf("inspect audited Go build inputs: %w: %s", err, redactGoDiagnostic(diagnostic.String(), environment))
		}
		return output.Bytes(), nil
	}
	run := func(args ...string) ([]byte, error) { return execute(tool, args...) }
	var assembly *goAssemblyInputs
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
			if assembly == nil {
				assembly, err = readGoAssemblyInputs(ctx, run, execute)
				if err != nil {
					return err
				}
			}
			for _, name := range pkg.SFiles {
				state := &goAssemblyState{ctx: ctx, inputs: assembly, packageDir: pkg.Dir, validate: validateLocalInput, macros: map[string]bool{}}
				for name, defined := range assembly.macros {
					state.macros[name] = defined
				}
				if err := state.pushFile(filepath.Join(pkg.Dir, name)); err != nil {
					return err
				}
				if err := state.scan(); err != nil {
					return err
				}
				if len(state.conditions) != 0 {
					return fmt.Errorf("vendored assembly has an unclosed conditional: %s", name)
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

type goAssemblyInputs struct {
	macros  map[string]bool
	headers map[string]string
}

// These definitions follow cmd/go's assembler flags, using the selected
// toolchain's effective environment rather than Studio's host architecture.
func goAssemblyMacros(settings map[string]string) (map[string]bool, error) {
	if !goversion.IsValid(settings["GOVERSION"]) {
		return nil, errors.New("selected Go toolchain did not report a supported assembler version")
	}
	legacyFeatures := goversion.Compare(settings["GOVERSION"], "go1.23") < 0
	if settings["GOOS"] == "" || settings["GOARCH"] == "" {
		return nil, errors.New("selected Go toolchain did not report its assembler platform")
	}
	feature := map[string]string{"386": "GO386", "amd64": "GOAMD64", "arm": "GOARM", "arm64": "GOARM64", "mips": "GOMIPS", "mipsle": "GOMIPS", "mips64": "GOMIPS64", "mips64le": "GOMIPS64", "ppc64": "GOPPC64", "ppc64le": "GOPPC64", "riscv64": "GORISCV64"}[settings["GOARCH"]]
	if legacyFeatures && (feature == "GOARM64" || feature == "GORISCV64") {
		feature = ""
	}
	if feature != "" && settings[feature] == "" {
		return nil, fmt.Errorf("selected Go assembler setting is unavailable: %s", feature)
	}
	macros := map[string]bool{"GOOS_" + settings["GOOS"]: true, "GOARCH_" + settings["GOARCH"]: true}
	add := func(name string) { macros[name+"_"+settings[name]] = true }
	switch settings["GOARCH"] {
	case "386":
		add("GO386")
	case "amd64":
		add("GOAMD64")
	case "mips", "mipsle":
		add("GOMIPS")
	case "mips64", "mips64le":
		add("GOMIPS64")
	case "riscv64":
		if !legacyFeatures {
			add("GORISCV64")
		}
	case "ppc64", "ppc64le":
		if settings["GOPPC64"] != "power8" && settings["GOPPC64"] != "power9" && settings["GOPPC64"] != "power10" {
			return nil, errors.New("selected Go assembler powerpc feature level is unsupported")
		}
		for _, level := range []string{"power8", "power9", "power10"} {
			macros["GOPPC64_"+level] = true
			if level == settings["GOPPC64"] {
				break
			}
		}
	case "arm":
		version, _, _ := strings.Cut(settings["GOARM"], ",")
		if version != "5" && version != "6" && version != "7" {
			return nil, errors.New("selected Go assembler arm feature level is unsupported")
		}
		for _, level := range []string{"5", "6", "7"} {
			macros["GOARM_"+level] = true
			if strings.HasPrefix(settings["GOARM"], level) {
				break
			}
		}
	case "arm64":
		if legacyFeatures {
			break
		}
		version, _, _ := strings.Cut(settings["GOARM64"], ",")
		if !strings.HasPrefix(version, "v8.") && !strings.HasPrefix(version, "v9.") {
			return nil, errors.New("selected Go assembler arm64 feature level is unsupported")
		}
		if version != "v8.0" || strings.Contains(settings["GOARM64"], ",lse") {
			macros["GOARM64_LSE"] = true
		}
	case "loong64", "s390x", "wasm":
	default:
		return nil, errors.New("selected Go architecture has unsupported assembler definitions")
	}
	return macros, nil
}

func readGoAssemblyInputs(ctx context.Context, run func(...string) ([]byte, error), execute func(string, ...string) ([]byte, error)) (*goAssemblyInputs, error) {
	data, err := run("env", "-json", "GOVERSION", "GOOS", "GOARCH", "GO386", "GOAMD64", "GOARM", "GOARM64", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64")
	if err != nil {
		return nil, err
	}
	settings := map[string]string{}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("read selected Go assembler settings: %w", err)
	}
	macros, err := goAssemblyMacros(settings)
	if err != nil {
		return nil, err
	}
	parent := ""
	if execution, ok := ctx.Value(goBuildExecutionKey{}).(*goBuildExecution); ok {
		parent = execution.temporary
	}
	directory, err := os.MkdirTemp(parent, "obstudio-compiler-headers-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	path := filepath.Join(directory, "main.go")
	if err := os.WriteFile(path, []byte(goAssemblyHeaderReader), 0600); err != nil {
		return nil, err
	}
	// Compile trusted verifier code into owned work space. Container /tmp is
	// deliberately noexec, so the helper uses the same bind mount as app builds.
	binary := filepath.Join(directory, "headers")
	if settings["GOOS"] == "windows" {
		binary += ".exe"
	}
	if _, err := run("build", "-o", binary, path); err != nil {
		return nil, fmt.Errorf("build selected Go compiler header reader: %w", err)
	}
	data, err = execute(binary)
	if err != nil {
		return nil, fmt.Errorf("inspect selected Go compiler headers: %w", err)
	}
	headers := map[string]string{}
	if err := json.Unmarshal(data, &headers); err != nil {
		return nil, fmt.Errorf("read selected Go compiler headers: %w", err)
	}
	return &goAssemblyInputs{macros: macros, headers: headers}, nil
}

const goAssemblyHeaderReader = `package main
import("encoding/json";"fmt";"io";"os";"path/filepath";"runtime";"strings";"unicode/utf8")
func main(){if err:=read();err!=nil{fmt.Fprintln(os.Stderr,err);os.Exit(1)}}
func read()error{
 directory:=filepath.Join(runtime.GOROOT(),"pkg","include")
 entries,err:=os.ReadDir(directory);if err!=nil{return err}
 headers:=map[string]string{};total:=0
 for _,entry:=range entries{
  if entry.IsDir()||!strings.HasSuffix(entry.Name(),".h"){continue}
  f,err:=os.Open(filepath.Join(directory,entry.Name()));if err!=nil{return err}
  data,err:=io.ReadAll(io.LimitReader(f,65537));f.Close();if err!=nil{return err}
  total+=len(data);if len(data)>65536||total>524288||len(headers)>=128||!utf8.Valid(data){return fmt.Errorf("compiler headers exceed inspection limits")}
  headers[entry.Name()]=string(data)
 }
 return json.NewEncoder(os.Stdout).Encode(headers)
}
`

type goAssemblyState struct {
	ctx        context.Context
	inputs     *goAssemblyInputs
	packageDir string
	validate   func(string) error
	macros     map[string]bool
	conditions []bool
	generated  bool
	lexers     []*goAssemblyLexer
	files      int
	bytes      int
}

func (s *goAssemblyState) enabled() bool {
	return len(s.conditions) == 0 || s.conditions[len(s.conditions)-1]
}

func (s *goAssemblyState) pushFile(path string) error {
	if err := s.validate(path); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64((64<<20)-s.bytes)+1))
	if err != nil {
		return err
	}
	return s.push(path, data)
}

func (s *goAssemblyState) include(name string) error {
	path := filepath.Join(s.packageDir, name)
	if filepath.IsAbs(name) {
		path = name
	}
	if _, err := os.Stat(path); err == nil {
		return s.pushFile(path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if name == "go_asm.h" {
		// The compiler creates this from inventoried Go declarations. Its exact
		// definitions are unavailable until compilation, so do not guess them.
		s.generated = true
		for name, defined := range s.macros {
			if !defined {
				delete(s.macros, name)
			}
		}
		return nil
	}
	if filepath.IsLocal(name) && filepath.Base(name) == name {
		if data, ok := s.inputs.headers[name]; ok {
			return s.push(name, []byte(data))
		}
	}
	return fmt.Errorf("vendored assembly header is unavailable in audited source: %s", name)
}

type goAssemblyLexer struct {
	scanner scanner.Scanner
	path    string
	err     error
}

func (s *goAssemblyState) push(path string, content []byte) error {
	s.files++
	s.bytes += len(content)
	if len(s.lexers) >= 100 || s.files > 4096 || s.bytes > 64<<20 {
		return errors.New("vendored assembly includes exceed inspection limits")
	}
	lexer := &goAssemblyLexer{path: path}
	lexer.scanner.Init(bytes.NewReader(content))
	lexer.scanner.Mode = scanner.GoTokens &^ scanner.ScanRawStrings
	lexer.scanner.Whitespace = 1<<'\t' | 1<<'\r' | 1<<' '
	lexer.scanner.IsIdentRune = func(char rune, index int) bool {
		return unicode.IsLetter(char) || char == '_' || char == '·' || char == '∕' || index > 0 && unicode.IsDigit(char)
	}
	lexer.scanner.Error = func(scan *scanner.Scanner, message string) {
		if lexer.err == nil {
			lexer.err = fmt.Errorf("read vendored assembly %s:%d: %s", path, scan.Pos().Line, message)
		}
	}
	s.lexers = append(s.lexers, lexer)
	return nil
}

// A header's EOF resumes the including file without inventing a newline.
// This is important when a macro definition ends at that boundary.
func (s *goAssemblyState) next() (rune, string, string, error) {
	for len(s.lexers) > 0 {
		if err := s.ctx.Err(); err != nil {
			return 0, "", "", err
		}
		lexer := s.lexers[len(s.lexers)-1]
		token := lexer.scanner.Scan()
		if lexer.err != nil {
			return 0, "", "", lexer.err
		}
		if token == scanner.EOF {
			s.lexers = s.lexers[:len(s.lexers)-1]
			continue
		}
		return token, lexer.scanner.TokenText(), lexer.path, nil
	}
	return scanner.EOF, "", "", nil
}

func (s *goAssemblyState) scan() error {
	lineStart, continued, macroDefinition, macroBody := true, false, false, false
	for {
		token, _, path, err := s.next()
		if err != nil {
			return err
		}
		if token == scanner.EOF {
			if macroDefinition && macroBody {
				return errors.New("vendored assembly macro definition needs a final newline")
			}
			return nil
		}
		if token == '\n' {
			if !continued {
				macroDefinition, macroBody = false, false
			}
			lineStart, continued = !continued, false
			continue
		}
		if macroDefinition {
			macroBody = true
		}
		continued = macroDefinition && token == '\\' && !continued
		if !lineStart {
			if token == '#' {
				return fmt.Errorf("macro-generated preprocessor directives are unsupported by the Go runtime verifier: %s", path)
			}
			continue
		}
		lineStart = false
		if token != '#' {
			continue
		}
		kind, directive, _, err := s.next()
		if err != nil {
			return err
		}
		if kind != scanner.Ident {
			return fmt.Errorf("vendored assembly directive needs a name: %s", path)
		}
		switch directive {
		case "ifdef", "ifndef":
			if len(s.conditions) >= 4096 {
				return errors.New("vendored assembly condition nesting exceeds inspection limits")
			}
			kind, name, _, err := s.next()
			if err != nil {
				return err
			}
			if kind != scanner.Ident {
				return fmt.Errorf("vendored assembly conditional needs a macro name: %s", path)
			}
			active := false
			if s.enabled() {
				defined, known := s.macros[name]
				if !known && s.generated {
					return fmt.Errorf("vendored assembly condition depends on unavailable generated compiler definitions: %s (%s)", name, path)
				}
				active = defined == (directive == "ifdef")
			}
			s.conditions = append(s.conditions, active)
		case "else":
			n := len(s.conditions)
			if n == 0 {
				return fmt.Errorf("vendored assembly has an unmatched #else: %s", path)
			}
			if n == 1 || s.conditions[n-2] {
				s.conditions[n-1] = !s.conditions[n-1]
			}
		case "endif":
			if len(s.conditions) == 0 {
				return fmt.Errorf("vendored assembly has an unmatched #endif: %s", path)
			}
			s.conditions = s.conditions[:len(s.conditions)-1]
		case "define", "undef":
			if s.enabled() {
				kind, name, _, err := s.next()
				if err != nil {
					return err
				}
				if kind != scanner.Ident {
					return fmt.Errorf("vendored assembly directive needs a macro name: %s", path)
				}
				s.macros[name] = directive == "define"
				macroDefinition = directive == "define"
			}
		case "include":
			if !s.enabled() {
				continue
			}
			kind, text, _, err := s.next()
			if err != nil {
				return err
			}
			if kind != scanner.String {
				return fmt.Errorf("vendored assembly requires a literal header path: %s", path)
			}
			name, err := strconv.Unquote(text)
			if err != nil {
				return err
			}
			kind, _, _, err = s.next()
			if err != nil {
				return err
			}
			if kind != '\n' {
				return fmt.Errorf("vendored assembly include needs a newline: %s", path)
			}
			lineStart, continued = true, false
			if err := s.include(name); err != nil {
				return err
			}
		}
	}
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
