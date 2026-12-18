package organizationrules

import (
	"archive/zip"
	"context"
	_ "embed"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/containerapp/main.go
var containerProofApplication string

func containerProofImage(t *testing.T) string {
	t.Helper()
	image := os.Getenv("OBSTUDIO_CONTAINER_SOURCE_IMAGE")
	if image == "" {
		t.Skip("set OBSTUDIO_CONTAINER_SOURCE_IMAGE to run actual Linux Docker source-build proof")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("actual container proof must run on a Linux Docker runner")
	}
	return image
}

func containerProofPlan(t *testing.T, root string) (Verification, TestInputs, RuntimeConfig) {
	t.Helper()
	file, err := Validate([]byte(`apiVersion: obstudio.rules/v1alpha3
scope: organization
rules:
  - id: DEPTH
    description: Record the queue depth.
    appliesTo: all_applications
    cases: [success]
    check: {type: metric.required, name: queue.depth, dataType: gauge, unit: "1"}
  - id: OWNER
    description: Identify the configured owner.
    appliesTo: all_applications
    cases: [success]
    check:
      type: resource.attributes
      signals: [metrics]
      attributes:
        service.name: {type: string, equals: orders}
        team.name: {type: string, equals: checkout}
`))
	if err != nil {
		t.Fatal(err)
	}
	bindings := runtimeSourceBindings(t, root, Bindings{Rules: file.Hash})
	inventory := Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}}
	plan := Plan(file, inventory, bindings)
	inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {Image: containerProofImage(t), GoPackage: ".", Command: []string{"/stale-image-program", "declared argument"}, Env: map[string]string{"OTEL_SERVICE_NAME": "orders", "TEAM_NAME": "checkout"}, ShutdownPath: "/shutdown"}}, Requests: []RequestInput{{Target: "app", Case: "success", Method: "GET", Path: "/orders", ExpectedStatus: 200}}}
	return plan, inputs, RuntimeConfig{Isolation: "container", Sampling: "always_on", TimeoutSeconds: 120}
}

func containerProofSource(t *testing.T, source string) string {
	t.Helper()
	return runtimeBuildFixture(t, map[string]string{"go.mod": "module owned-container-proof\n\ngo 1.22.0\n", "main.go": source, "asset.txt": "declared resource"})
}

func TestContainerOwnedSourceBuildAndRuntime(t *testing.T) {
	containerProofImage(t)
	for _, key := range []string{"RULES_READ_TOKEN", "CI_JOB_TOKEN", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET"} {
		t.Setenv(key, "runner-only-test-secret")
	}
	root := containerProofSource(t, containerProofApplication)
	plan, inputs, config := containerProofPlan(t, root)
	if err := RunChecks(context.Background(), root, &plan, inputs, config, nil); err != nil {
		t.Fatal(err)
	}
	plan.Finish(plan.Bindings)
	if plan.Status != "PASS" {
		for _, check := range plan.Checks {
			t.Logf("%s: %+v", check.Rule.ID, check.Attempts)
		}
		t.Fatal("owned source build did not produce runtime proof", plan.Status)
	}
	first := plan.Checks[0].Attempts[0].Capture.Artifact
	if first == "" || first == inputs.Applications["app"].Image {
		t.Fatal("capture identifies the image instead of the actual built binary")
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(strings.ReplaceAll(containerProofApplication, "queue.depth", "wrong.metric")), 0600); err != nil {
		t.Fatal(err)
	}
	changed, inputs, config := containerProofPlan(t, root)
	if err := RunChecks(context.Background(), root, &changed, inputs, config, nil); err != nil {
		t.Fatal(err)
	}
	changed.Finish(changed.Bindings)
	if changed.Status != "FAIL" || changed.Checks[0].Attempts[0].Capture == nil || changed.Checks[0].Attempts[0].Capture.Artifact == first {
		t.Fatal("source repair did not change executed behavior and artifact", changed.Status)
	}
}

func TestContainerOwnedSourceRejectsStaleAndUninventoriedInputs(t *testing.T) {
	containerProofImage(t)
	for _, mode := range []string{"stale-source", "ignored-go", "external-replace"} {
		t.Run(mode, func(t *testing.T) {
			root := containerProofSource(t, containerProofApplication)
			plan, inputs, config := containerProofPlan(t, root)
			switch mode {
			case "stale-source":
				if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(containerProofApplication+"\n// changed after planning\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "ignored-go":
				if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("generated.go\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "generated.go"), []byte("package main\nfunc init(){panic(\"ignored input ran\")}\n"), 0600); err != nil {
					t.Fatal(err)
				}
				plan, inputs, config = containerProofPlan(t, root)
			case "external-replace":
				outside := runtimeBuildFixture(t, map[string]string{"go.mod": "module external\n\ngo 1.22.0\n", "value.go": "package external\nfunc init(){panic(\"external source ran\")}\n"})
				data := "module owned-container-proof\n\ngo 1.22.0\nrequire external v0.0.0\nreplace external => " + filepath.ToSlash(outside) + "\n"
				if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(strings.Replace(containerProofApplication, "import (", "import (_ \"external\";", 1)), 0600); err != nil {
					t.Fatal(err)
				}
				plan, inputs, config = containerProofPlan(t, root)
			}
			if err := RunChecks(context.Background(), root, &plan, inputs, config, nil); err != nil {
				t.Fatal(err)
			}
			plan.Finish(plan.Bindings)
			if plan.Status != "BLOCKED" {
				t.Fatal("unbound source produced runtime evidence", plan.Status)
			}
		})
	}
}

func TestContainerOwnedSourceCancellationIsBounded(t *testing.T) {
	containerProofImage(t)
	root := containerProofSource(t, containerProofApplication)
	plan, inputs, config := containerProofPlan(t, root)
	app := inputs.Applications["app"]
	app.Env["HANG_REQUEST"] = "1"
	built, cleanup, err := prepareGoApplication(context.Background(), root, app, config)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := time.Now()
	capture, err := captureRequest(ctx, root, built, inputs.Requests[0], plan.Checks[0].Target, plan.routeInventory, config)
	if err == nil || !strings.Contains(err.Error(), "test request") || capture.RequestStarted == 0 || capture.Complete || time.Since(started) > 15*time.Second {
		t.Fatal("canceled container did not stop with incomplete evidence", err)
	}
}

func TestContainerOwnedSourceIgnoresStaleImageBinary(t *testing.T) {
	image := containerProofImage(t)
	root := containerProofSource(t, containerProofApplication)
	imageContext := t.TempDir()
	command := exec.Command("go", "build", "-o", filepath.Join(imageContext, "stale"), ".")
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	dockerfile := "FROM " + image + "\nCOPY stale /stale\nENTRYPOINT [\"/stale\"]\nCMD [\"declared argument\"]\n"
	if err := os.WriteFile(filepath.Join(imageContext, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		t.Fatal(err)
	}
	tag := "obstudio-container-proof-" + randomHex(12)
	build := exec.Command("docker", "build", "--pull=false", "--network=none", "-q", "-t", tag, imageContext)
	output, err := build.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(output))
	}
	defer exec.Command("docker", "image", "rm", "--force", tag).Run()
	inspect := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", tag)
	pinned, err := inspect.Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(strings.ReplaceAll(containerProofApplication, "queue.depth", "wrong.metric")), 0600); err != nil {
		t.Fatal(err)
	}
	plan, inputs, config := containerProofPlan(t, root)
	app := inputs.Applications["app"]
	app.Image = strings.TrimSpace(string(pinned))
	inputs.Applications["app"] = app
	if err := RunChecks(context.Background(), root, &plan, inputs, config, nil); err != nil {
		t.Fatal(err)
	}
	plan.Finish(plan.Bindings)
	if plan.Status != "FAIL" || plan.Checks[0].Attempts[0].Capture == nil {
		t.Fatal("stale image binary supplied passing telemetry", plan.Status, plan.Checks)
	}
}

func TestContainerOwnedSourceSupportsInventoriedDependencies(t *testing.T) {
	containerProofImage(t)
	for _, mode := range []string{"internal-replace", "vendor", "approved-cache", "source-link"} {
		t.Run(mode, func(t *testing.T) {
			root := containerProofSource(t, containerProofApplication)
			main := strings.Replace(containerProofApplication, "import (", "import (_ \"fixture.test/dependency\";", 1)
			module := "module owned-container-proof\n\ngo 1.22.0\nrequire fixture.test/dependency v1.0.0\n"
			write := func(name, text string) {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "internal-replace":
				module += "replace fixture.test/dependency => ./dependency\n"
				write("dependency/go.mod", "module fixture.test/dependency\n\ngo 1.22.0\n")
				write("dependency/value.go", "package dependency\n")
			case "vendor":
				write("vendor/modules.txt", "# fixture.test/dependency v1.0.0\n## explicit; go 1.22.0\nfixture.test/dependency\n")
				write("vendor/fixture.test/dependency/value.go", "package dependency\n")
			case "approved-cache":
				proxy := t.TempDir()
				cache := t.TempDir()
				prefix := filepath.Join(proxy, "fixture.test/dependency/@v")
				if err := os.MkdirAll(prefix, 0755); err != nil {
					t.Fatal(err)
				}
				goMod := "module fixture.test/dependency\n\ngo 1.22.0\n"
				for suffix, data := range map[string]string{".mod": goMod, ".info": `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`} {
					if err := os.WriteFile(filepath.Join(prefix, "v1.0.0"+suffix), []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				file, err := os.Create(filepath.Join(prefix, "v1.0.0.zip"))
				if err != nil {
					t.Fatal(err)
				}
				archive := zip.NewWriter(file)
				for name, data := range map[string]string{"go.mod": goMod, "value.go": "package dependency\n"} {
					entry, err := archive.Create("fixture.test/dependency@v1.0.0/" + name)
					if err != nil {
						t.Fatal(err)
					}
					fmt.Fprint(entry, data)
				}
				if err := archive.Close(); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				write("go.mod", module)
				write("main.go", main)
				download := exec.Command("go", "mod", "download", "fixture.test/dependency")
				download.Dir = root
				download.Env = append(os.Environ(), "GOMODCACHE="+cache, "GOPROXY=file://"+proxy, "GOSUMDB=off")
				if output, err := download.CombinedOutput(); err != nil {
					t.Fatal(err, string(output))
				}
				t.Setenv("GOMODCACHE", cache)
			case "source-link":
				module = "module owned-container-proof\n\ngo 1.22.0\n"
				main = strings.Replace(containerProofApplication, `os.ReadFile("asset.txt")`, `os.ReadFile("resource-link.txt")`, 1)
				if err := os.Symlink("asset.txt", filepath.Join(root, "resource-link.txt")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("unbuilt-output", filepath.Join(root, "dangling-link")); err != nil {
					t.Fatal(err)
				}
			}
			write("go.mod", module)
			write("main.go", main)
			plan, inputs, config := containerProofPlan(t, root)
			if err := RunChecks(context.Background(), root, &plan, inputs, config, nil); err != nil {
				t.Fatal(err)
			}
			plan.Finish(plan.Bindings)
			if plan.Status != "PASS" {
				for _, check := range plan.Checks {
					t.Logf("%+v", check.Attempts)
				}
				t.Fatal(mode, plan.Status)
			}
		})
	}
}

func TestContainerOwnedSourceRejectsUnpinnedToolchain(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module image-input\n\ngo 1.22.0\n", "main.go": "package main\nfunc main(){}\n"})
	for _, image := range []string{"golang:latest", "golang:1.22", "sha256:bad"} {
		_, cleanup, err := prepareContainerGoApplication(context.Background(), root, ApplicationInput{GoPackage: ".", Image: image}, RuntimeConfig{TimeoutSeconds: 1})
		cleanup()
		if err == nil || !strings.Contains(err.Error(), "pinned") {
			t.Fatal("accepted floating toolchain", image, err)
		}
	}
}

func TestContainerGoBuildBoundsParallelism(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("container source builds require Linux")
	}
	root := containerProofSource(t, containerProofApplication)
	tools := t.TempDir()
	record := filepath.Join(tools, "docker-arguments")
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOMAXPROCS", "128")
	docker := `#!/bin/sh
case "$1" in
image) printf 'linux arm64\n' ;;
run) printf '%s\n' "$@" > "${0%/*}/docker-arguments"; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(tools, "docker"), []byte(docker), 0755); err != nil {
		t.Fatal(err)
	}
	app := ApplicationInput{GoPackage: ".", Image: "sha256:" + strings.Repeat("a", 64)}
	_, cleanup, err := prepareContainerGoApplication(context.Background(), root, app, RuntimeConfig{TimeoutSeconds: 10})
	defer cleanup()
	if err == nil || !strings.Contains(err.Error(), "read Go dependency routing configuration failed") {
		t.Fatalf("did not reach the containerized Go command: %v", err)
	}
	arguments, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	limit := fmt.Sprintf("\n--env\nGOMAXPROCS=%d\n", min(runtime.GOMAXPROCS(0), 4))
	if !strings.Contains(string(arguments), limit) || !strings.Contains(string(arguments), "\n--pids-limit=128\n") {
		t.Fatalf("Go build needs bounded parallelism and the existing PID limit, got:\n%s", arguments)
	}
}

func TestContainerSourceSnapshotPreservesInventoryIdentity(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module snapshot\n\ngo 1.22.0\n", "main.go": "package main\nfunc main(){}\n", "asset.txt": "bound resource", ".gitignore": "ignored.txt\n"})
	if err := os.WriteFile(filepath.Join(root, "ignored.txt"), []byte("not an input"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"resource-link": "asset.txt", "dangling-link": "not-built"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	code, revision, err := CodeIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := t.TempDir()
	ctx, err := snapshotContainerSource(context.Background(), root, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	actual, commit, err := CodeIdentity(ctx, snapshot)
	if err != nil || code != actual || revision != commit {
		t.Fatal("snapshot changed inventoried identity", code, actual, revision, commit, err)
	}
	for _, name := range []string{"ignored.txt", ".git"} {
		if _, err := os.Lstat(filepath.Join(snapshot, name)); !os.IsNotExist(err) {
			t.Fatal("uninventoried input entered snapshot", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "asset.txt"), []byte("later edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if actual, _, err := CodeIdentity(ctx, snapshot); err != nil || code != actual {
		t.Fatal("later edit changed frozen build inputs", actual, err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "external-link")); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotContainerSource(context.Background(), root, t.TempDir()); err == nil {
		t.Fatal("snapshot followed an external source link")
	}
}

func TestContainerSourceAndArtifactRemainAccessibleUnderUmask(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("umask is a Unix process setting")
	}
	if os.Getenv("OBSTUDIO_TEST_SNAPSHOT_UMASK") != "1" {
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "/bin/sh", "-c", `umask 077; exec "$1" -test.run=^TestContainerSourceAndArtifactRemainAccessibleUnderUmask$`, "snapshot-umask", executable)
		command.Env = append(os.Environ(), "OBSTUDIO_TEST_SNAPSHOT_UMASK=1")
		boundConversionProcess(command)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("restrictive-umask subprocess: %v\n%s", err, output)
		}
		return
	}
	root := runtimeBuildFixture(t, map[string]string{
		"go.mod": "module snapshot\n\ngo 1.22.0\n", "nested/main.go": "package main\nfunc main(){}\n",
		"assets/example.txt": "runtime fixture", "tools/run.sh": "#!/bin/sh\nexit 0\n",
	})
	if err := os.Chmod(filepath.Join(root, "tools/run.sh"), 0755); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(snapshot, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotContainerSource(context.Background(), root, snapshot); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".", "nested", "assets", "tools"} {
		info, err := os.Stat(filepath.Join(snapshot, name))
		if err != nil || info.Mode().Perm()&0005 != 0005 {
			t.Errorf("runtime UID cannot read/traverse snapshot directory %s: %v, %v", name, info, err)
		}
	}
	for _, name := range []string{"go.mod", "nested/main.go", "assets/example.txt", "tools/run.sh"} {
		info, err := os.Stat(filepath.Join(snapshot, name))
		if err != nil || info.Mode().Perm()&0004 == 0 || info.Mode().Perm()&0222 != 0 {
			t.Errorf("runtime source file lacks read-only access %s: %v, %v", name, info, err)
		}
	}
	binary := filepath.Join(t.TempDir(), "application")
	if err := os.WriteFile(binary, []byte("owned build artifact"), 0700); err != nil {
		t.Fatal(err)
	}
	container := &containerApplication{image: "test-image", binary: binary, source: snapshot}
	command, cleanup, err := container.command(context.Background(), ApplicationInput{Image: container.image, Command: []string{binary}, artifact: Digest([]byte("owned build artifact"))}, nil, "container:fixture-relay")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if !strings.Contains(strings.Join(command.Args, " "), "--user 65534:65534") {
		t.Fatal("runtime access test lost the unprivileged container boundary", command.Args)
	}
	if info, err := os.Stat(binary); err != nil || info.Mode().Perm()&0005 != 0005 || info.Mode().Perm()&0222 != 0 {
		t.Errorf("runtime UID cannot execute the owned read-only artifact: %v, %v", info, err)
	}
}

func TestContainerApplicationKeepsEnvironmentValuesOutOfArguments(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "application")
	content := []byte("verifier-owned artifact")
	if err := os.WriteFile(binary, content, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_PASSWORD", "inherited-value")
	t.Setenv("RUNNER_ONLY_SECRET", "runner-only")
	app := ApplicationInput{Image: "toolchain@sha256:" + strings.Repeat("a", 64), Command: []string{binary}, Env: map[string]string{"DATABASE_PASSWORD": "app-secret-sentinel"}, artifact: Digest(content)}
	container := &containerApplication{image: app.Image, binary: binary, source: root}
	command, cleanup, err := container.command(context.Background(), app, []string{"PORT=1234", "OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4321", "RUNNER_ONLY_SECRET=runner-only"}, "container:fixture-relay")
	if err != nil {
		t.Fatal(err)
	}
	arguments := strings.Join(command.Args, "\n")
	for _, flag := range []string{"--network\ncontainer:fixture-relay", "--memory\n512m", "--memory-swap\n512m", "--cpus\n2", "--pids-limit=128"} {
		if !strings.Contains(arguments, flag) {
			t.Errorf("application is missing runtime constraint %q", flag)
		}
	}
	if strings.Contains(arguments, containerSocketDirectory) {
		t.Fatal("application has access to the relay socket directory")
	}
	for _, value := range []string{"app-secret-sentinel", "inherited-value", "http://127.0.0.1:4321", "runner-only"} {
		if strings.Contains(arguments, value) {
			t.Fatal("environment value appeared in Docker arguments")
		}
	}
	defer cleanup()
	var environmentPath string
	for i, arg := range command.Args {
		if arg == "--env-file" {
			environmentPath = command.Args[i+1]
		}
	}
	data, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(environmentPath); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("container environment file must stay private", err)
	}
	values := map[string]string{}
	for _, entry := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	for key, expected := range map[string]string{"DATABASE_PASSWORD": "app-secret-sentinel", "PORT": "1234", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4321"} {
		if values[key] != expected {
			t.Fatal("container environment value changed", key)
		}
	}
	if _, ok := values["RUNNER_ONLY_SECRET"]; ok {
		t.Fatal("runner credential forwarded to application")
	}
	cleanup()
	if _, err := os.Stat(environmentPath); !os.IsNotExist(err) {
		t.Fatal("container environment file survived cleanup", err)
	}

}

func TestContainerApplicationPreservesDockerClientEnvironment(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "application")
	content := []byte("owned artifact")
	if err := os.WriteFile(binary, content, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", "unix:///runner-only.sock")
	app := ApplicationInput{Image: "toolchain@sha256:" + strings.Repeat("a", 64), Command: []string{binary}, Env: map[string]string{"DOCKER_HOST": "unix:///application-only.sock"}, artifact: Digest(content)}
	container := &containerApplication{image: app.Image, binary: binary, source: root}
	command, cleanup, err := container.command(context.Background(), app, nil, "container:fixture-relay")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	values := map[string]string{}
	for _, entry := range command.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	if values["DOCKER_HOST"] != "unix:///runner-only.sock" {
		t.Fatal("application settings retargeted the Docker client")
	}
}

func TestContainerApplicationRejectsMultilineEnvironment(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "application")
	content := []byte("owned artifact")
	if err := os.WriteFile(binary, content, 0600); err != nil {
		t.Fatal(err)
	}
	container := &containerApplication{image: "toolchain@sha256:" + strings.Repeat("a", 64), binary: binary, source: root}
	for _, env := range []map[string]string{{"KEY": "line1\nline2"}, {"KEY": "value\r"}, {"#COMMENT": "value"}, {"KEY\nINJECTED": "value"}} {
		app := ApplicationInput{Image: container.image, Command: []string{binary}, Env: env, artifact: Digest(content)}
		command, cleanup, err := container.command(context.Background(), app, nil, "container:fixture-relay")
		cleanup()
		if err == nil || command != nil {
			t.Fatal("unsupported environment was passed to Docker")
		}
	}
}

func TestContainerRuntimeRelayUsesOnlyItsOwnSocketMount(t *testing.T) {
	app := &containerApplication{image: "test-image", relay: "/fixture/relay"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	network, err := newContainerRuntimeNetwork(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	defer network.close()
	deadline, _ := ctx.Deadline()
	if got := network.command.Args[len(network.command.Args)-1]; got != strconv.FormatInt(deadline.UnixNano(), 10) {
		t.Fatalf("wrong relay deadline %s", got)
	}
	arguments := strings.Join(network.command.Args, "\n")
	for _, flag := range []string{
		"--network\nnone", "--name\n" + network.name, "--memory\n64m", "--memory-swap\n64m", "--cpus\n1",
		"source=" + network.sockets + ",target=" + containerSocketDirectory,
		"source=/fixture/relay,target=/obstudio/relay,readonly",
	} {
		if !strings.Contains(arguments, flag) {
			t.Errorf("relay is missing runtime constraint %q", flag)
		}
	}
}

func TestContainerRuntimeReportsRelayExitDuringStartup(t *testing.T) {
	done := make(chan struct{})
	close(done)
	network := &containerRuntimeNetwork{done: done}
	process := &runtimeProcess{done: make(chan struct{})}
	if err := network.waitForApplication(context.Background(), process); err == nil || !strings.Contains(err.Error(), "relay exited before") {
		t.Fatal("relay exit did not interrupt startup", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := network.waitForApplication(ctx, process); err == nil || !strings.Contains(err.Error(), "application did not start listening") {
		t.Fatal("application deadline was not reported", err)
	}
}

func TestContainerRuntimeDoesNotUseRelaySocketAfterApplicationExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the runtime relay uses Unix sockets on Linux")
	}
	directory, err := os.MkdirTemp("", "obstudio-relay-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	listener, err := net.Listen("unix", filepath.Join(directory, "app.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	network := &containerRuntimeNetwork{socketAddress: directory, done: make(chan struct{})}
	app := &runtimeProcess{done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := network.waitForApplication(ctx, app); err != nil {
		t.Fatalf("running application should be ready: %v", err)
	}
	close(app.done)
	if err := network.waitForApplication(ctx, app); err == nil || !strings.Contains(err.Error(), "application exited before ready") {
		t.Fatalf("relay socket hid the application exit: %v", err)
	}
}

func TestContainerRuntimeRelayReportsLostConnections(t *testing.T) {
	done := make(chan struct{})
	network := &containerRuntimeNetwork{sockets: t.TempDir(), done: done}
	if err := network.checkCapture(); err != nil {
		t.Fatal(err)
	}
	close(done)
	if err := network.checkCapture(); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatal("relay exit was not reported", err)
	}
	if err := os.WriteFile(filepath.Join(network.sockets, "overflow"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := network.checkCapture(); err == nil || !strings.Contains(err.Error(), "connection limit") {
		t.Fatal("relay overload was not reported", err)
	}
}
