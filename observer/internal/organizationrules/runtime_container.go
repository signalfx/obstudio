package organizationrules

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type goBuildExecutionKey struct{}

type goBuildExecution struct {
	command        func(context.Context, string, string, []string, ...string) *exec.Cmd
	temporary      string
	containerCache bool
}

func auditedGoCommand(ctx context.Context, tool, directory string, environment []string, args ...string) *exec.Cmd {
	if execution, ok := ctx.Value(goBuildExecutionKey{}).(*goBuildExecution); ok {
		return execution.command(ctx, tool, directory, environment, args...)
	}
	command := exec.CommandContext(ctx, tool, args...)
	command.Dir, command.Env = directory, environment
	boundConversionProcess(command)
	return command
}

type containerApplication struct {
	image, binary, source, relay string
}

type snapshotSource struct {
	SourceAdapter
	directory, revision string
	names               []string
}

func (source snapshotSource) Files(ctx context.Context, directory string) ([]string, error) {
	if directory == source.directory {
		return append([]string{}, source.names...), nil
	}
	return source.SourceAdapter.Files(ctx, directory)
}

func (source snapshotSource) Revision(ctx context.Context, directory string) (string, error) {
	if directory == source.directory {
		return source.revision, nil
	}
	return source.SourceAdapter.Revision(ctx, directory)
}

// Copy only the adapter's inventoried bytes. Ignored output, repository
// metadata and files already present in the image cannot enter this build.
func snapshotContainerSource(ctx context.Context, directory, destination string) (context.Context, error) {
	files, _, err := EvidenceSource(ctx, directory)
	if err != nil {
		return ctx, err
	}
	revision, err := sourceAdapter(ctx).Revision(ctx, directory)
	if err != nil {
		return ctx, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return ctx, err
	}
	defer root.Close()
	names := make([]string, 0, len(files))
	for _, file := range files {
		if !filepath.IsLocal(file.Path) {
			return ctx, errors.New("container source inventory contains a nonlocal path")
		}
		info, err := root.Lstat(file.Path)
		if err != nil {
			return ctx, err
		}
		path := filepath.Join(destination, file.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return ctx, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := root.Readlink(file.Path)
			if err != nil {
				return ctx, err
			}
			target := filepath.Clean(filepath.Join(filepath.Dir(file.Path), link))
			if filepath.IsAbs(link) || !filepath.IsLocal(target) {
				return ctx, fmt.Errorf("container source link escapes the inventory: %s", file.Path)
			}
			hash, err := digestLinkedSource(root, file.Path, nil)
			if err != nil || Digest([]byte(link+"\x00"+hash)) != file.SHA256 {
				return ctx, fmt.Errorf("inventoried source link changed while preparing the build: %s", file.Path)
			}
			if err := os.Symlink(link, path); err != nil {
				return ctx, err
			}
			names = append(names, file.Path)
			continue
		}
		if !info.Mode().IsRegular() {
			return ctx, fmt.Errorf("container source must be a regular file or internal link: %s", file.Path)
		}
		data, err := root.ReadFile(file.Path)
		if err != nil || Digest(data) != file.SHA256 {
			return ctx, fmt.Errorf("inventoried source changed while preparing the build: %s", file.Path)
		}
		mode := os.FileMode(0444)
		if info.Mode().Perm()&0111 != 0 {
			mode |= 0111
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			return ctx, err
		}
		if err := os.Chmod(path, mode); err != nil {
			return ctx, err
		}
		names = append(names, file.Path)
	}
	// These directories belong to the snapshot; the runtime UID needs to traverse them.
	if err := filepath.WalkDir(destination, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Chmod(path, 0755)
		}
		return nil
	}); err != nil {
		return ctx, err
	}
	return WithSourceAdapter(ctx, snapshotSource{SourceAdapter: sourceAdapter(ctx), directory: destination, revision: revision, names: names}), nil
}

func prepareContainerGoApplication(parent context.Context, directory string, app ApplicationInput, config RuntimeConfig) (ApplicationInput, func(), error) {
	noop := func() {}
	if app.GoPackage == "" {
		return app, noop, errors.New("container verification requires a verifier-owned source build with goPackage; prebuilt image commands cannot prove the audited application")
	}
	if !validGoBuildPackage(app.GoPackage) {
		return app, noop, errors.New("goPackage must be . or a relative package inside the audited application")
	}
	original, err := filepath.Abs(directory)
	if err != nil {
		return app, noop, err
	}
	original, err = filepath.EvalSymlinks(original)
	if err != nil {
		return app, noop, err
	}
	if !regexp.MustCompile(`^(?:[^\s]+@)?sha256:[0-9a-f]{64}$`).MatchString(app.Image) {
		return app, noop, errors.New("container Go toolchain image must be pinned by SHA-256 digest")
	}
	if runtime.GOOS != "linux" {
		return app, noop, errors.New("container verification requires a Linux Docker runner")
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(config.TimeoutSeconds)*time.Second)
	defer cancel()
	inspect := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Os}} {{.Architecture}}", app.Image)
	output := &boundedOutput{limit: 4096}
	inspect.Stdout, inspect.Stderr = output, io.Discard
	boundConversionProcess(inspect)
	if err := inspect.Run(); err != nil {
		return app, noop, errors.New("pinned container Go toolchain image is unavailable; provision it on the protected runner")
	}
	platform := strings.Fields(output.String())
	if len(platform) != 2 || platform[0] != "linux" {
		return app, noop, errors.New("container Go toolchain image must target Linux")
	}
	work, err := os.MkdirTemp("", "obstudio-container-build-*")
	if err != nil {
		return app, noop, err
	}
	var containers []func()
	cleanup := func() {
		for _, stop := range containers {
			stop()
		}
		_ = os.RemoveAll(work)
	}
	snapshot := filepath.Join(work, "source")
	if err := os.Mkdir(snapshot, 0755); err != nil {
		cleanup()
		return app, noop, err
	}
	buildContext, err := snapshotContainerSource(ctx, directory, snapshot)
	if err != nil {
		cleanup()
		return app, noop, err
	}
	// Go uses GOMAXPROCS for build parallelism. Bound compiler subprocesses to
	// fit within the container's PID limit on runners with many CPUs.
	goParallelism := strconv.Itoa(min(runtime.GOMAXPROCS(0), 4))
	execution := &goBuildExecution{temporary: work, containerCache: true}
	execution.command = func(call context.Context, tool, commandDirectory string, environment []string, args ...string) *exec.Cmd {
		values := map[string]string{}
		for _, entry := range environment {
			name, value, _ := strings.Cut(entry, "=")
			values[name] = value
		}
		values["GOOS"], values["GOARCH"] = "linux", platform[1]
		values["GOCACHE"] = filepath.Join(work, "cache")
		mounts := []string{"type=bind,source=" + work + ",target=" + work, "type=bind,source=" + snapshot + ",target=" + snapshot + ",readonly", "type=bind,source=" + original + ",target=" + original + ",readonly"}
		// Only the existing Go dependency policy and read-only module cache
		// enter compilation. They are never mounted into the application.
		cache := values["GOMODCACHE"]
		if cache == "" {
			if home, err := os.UserHomeDir(); err == nil {
				candidate := filepath.Join(home, "go", "pkg", "mod")
				if info, err := os.Stat(candidate); err == nil && info.IsDir() {
					cache = candidate
				}
			}
		}
		if info, err := os.Stat(cache); err == nil && info.IsDir() {
			values["GOMODCACHE"] = cache
			mounts = append(mounts, "type=bind,source="+cache+",target="+cache+",readonly")
		}
		policy := values["GOENV"]
		if policy == "" {
			if config, err := os.UserConfigDir(); err == nil {
				policy = filepath.Join(config, "go", "env")
			}
		}
		if info, err := os.Stat(policy); err == nil && info.Mode().IsRegular() {
			values["GOENV"] = policy
			mounts = append(mounts, "type=bind,source="+policy+",target="+policy+",readonly")
		}
		allowed := strings.Fields("GOFLAGS GOWORK GOTOOLCHAIN GOOS GOARCH GOEXPERIMENT GO111MODULE CGO_ENABLED GOPROXY GOPRIVATE GONOPROXY GONOSUMDB GOSUMDB GOVCS GOAUTH GOINSECURE GOPATH GOMODCACHE GOCACHE GOCACHEPROG GOENV")
		workingDirectory := snapshot
		if commandDirectory == original {
			workingDirectory = original
		}
		arguments := []string{
			"--network", "none",
			"--user", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
			"--workdir", workingDirectory,
			"--env", "GOMAXPROCS=" + goParallelism,
		}
		for _, mount := range mounts {
			arguments = append(arguments, "--mount", mount)
		}
		for _, name := range allowed {
			if value, ok := values[name]; ok {
				arguments = append(arguments, "--env", name)
				environment = append(environment, name+"="+value)
			}
		}
		arguments = append(arguments, "--entrypoint", tool, app.Image)
		arguments = append(arguments, args...)
		command, stop := ownedDockerCommand(call, arguments...)
		command.Env = environment
		containers = append(containers, stop)
		return command
	}
	buildContext = context.WithValue(buildContext, goBuildExecutionKey{}, execution)
	localConfig := config
	localConfig.Isolation = "process"
	if localConfig.GoBinary == "" {
		localConfig.GoBinary = "go"
	}
	environment, err := auditedGoEnvironment(buildContext, localConfig.GoBinary)
	if err == nil {
		err = validateGoBuildInputs(buildContext, localConfig.GoBinary, directory, app.GoPackage, environment)
	}
	if err != nil {
		cleanup()
		return app, noop, fmt.Errorf("container build input closure is unfinished: %w", err)
	}
	built, binaryCleanup, err := prepareGoApplication(buildContext, snapshot, app, localConfig)
	if err != nil {
		cleanup()
		return app, noop, fmt.Errorf("container source build is unfinished; prepopulate its approved module cache for offline compilation: %w", err)
	}
	containers = append(containers, binaryCleanup)
	relay, err := buildContainerRelay(ctx, work, app.Image, localConfig.GoBinary, platform[1])
	if err != nil {
		cleanup()
		return app, noop, err
	}
	built.container = &containerApplication{image: app.Image, binary: built.Command[0], source: snapshot, relay: relay}
	return built, cleanup, nil
}

func ownedDockerCommand(ctx context.Context, args ...string) (*exec.Cmd, func()) {
	return ownedDockerCommandNamed(ctx, "obstudio-verifier-"+randomHex(12), args...)
}

func ownedDockerCommandNamed(ctx context.Context, name string, args ...string) (*exec.Cmd, func()) {
	command := exec.CommandContext(ctx, "docker", append([]string{"run", "--rm", "--pull=never", "--name", name, "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=128", "--tmpfs=/tmp:rw,nosuid,nodev,size=536870912"}, args...)...)
	var stopped sync.Once
	stop := func() {
		stopped.Do(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			remove := exec.CommandContext(cleanup, "docker", "rm", "--force", name)
			remove.WaitDelay = time.Second
			_ = remove.Run()
		})
	}
	command.Cancel = func() error {
		stop()
		return command.Process.Kill()
	}
	command.WaitDelay = 2 * time.Second
	return command, stop
}

func (container *containerApplication) command(ctx context.Context, app ApplicationInput, environment []string, network string) (*exec.Cmd, func(), error) {
	noop := func() {}
	binary, err := os.ReadFile(container.binary)
	if err != nil || Digest(binary) != app.artifact || app.Image != container.image {
		return nil, noop, errors.New("verifier-owned container application artifact changed before execution")
	}
	if err := os.Chmod(container.binary, 0555); err != nil {
		return nil, noop, err
	}
	args := []string{"--interactive", "--network", network, "--memory", "512m", "--memory-swap", "512m", "--cpus", "2", "--user", "65534:65534", "--workdir", "/candidate", "--mount", "type=bind,source=" + container.source + ",target=/candidate,readonly", "--mount", "type=bind,source=" + container.binary + ",target=/obstudio/application,readonly", "--entrypoint", "/obstudio/application"}
	settings := map[string]string{}
	for _, entry := range environment {
		key, value, _ := strings.Cut(entry, "=")
		if key == "PORT" || strings.HasPrefix(key, "OTEL_") {
			settings[key] = value
		}
	}
	for key, value := range app.Env {
		settings[key] = value
	}
	keys := make([]string, 0, len(settings))
	for key := range settings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var values strings.Builder
	for _, key := range keys {
		if key == "" || strings.ContainsAny(key, "=\x00\r\n \t") || strings.HasPrefix(key, "#") || strings.ContainsAny(settings[key], "\x00\r\n") {
			return nil, noop, errors.New("container environment requires valid keys and single-line values")
		}
		fmt.Fprintf(&values, "%s=%s\n", key, settings[key])
	}
	envFile, err := os.CreateTemp("", "obstudio-container-env-*")
	if err != nil {
		return nil, noop, err
	}
	if _, err := envFile.WriteString(values.String()); err != nil {
		_ = envFile.Close()
		_ = os.Remove(envFile.Name())
		return nil, noop, err
	}
	if err := envFile.Close(); err != nil {
		_ = os.Remove(envFile.Name())
		return nil, noop, err
	}
	args = append(args, "--env-file", envFile.Name(), container.image)
	args = append(args, app.Command[1:]...)
	command, stop := ownedDockerCommand(ctx, args...)
	cleanup := func() {
		if command.Process != nil {
			stop()
		}
		_ = os.Remove(envFile.Name())
	}
	return command, cleanup, nil
}
