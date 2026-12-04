package organizationrules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLocalGoBuildUsesSourceInsteadOfPrebuiltCommand(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module source-build-fixture\n\ngo 1.25.0\n", "main.go": "package main\nfunc main(){println(\"first\")}\n"})
	source := filepath.Join(root, "main.go")
	config := RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
	input := ApplicationInput{GoPackage: ".", Command: []string{"stale-prebuilt-executable"}}
	first, cleanup, err := prepareGoApplication(context.Background(), root, input, config)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if first.Command[0] == input.Command[0] || first.artifact == "" {
		t.Fatal("reused unbound prebuilt command")
	}
	_ = os.WriteFile(source, []byte("package main\nfunc main(){println(\"repaired source\")}\n"), 0600)
	second, cleanupSecond, err := prepareGoApplication(context.Background(), root, input, config)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupSecond()
	if first.artifact == second.artifact {
		t.Fatal("source repair did not change the application artifact")
	}
	if _, _, err := prepareGoApplication(context.Background(), root, ApplicationInput{Command: first.Command}, config); err == nil || !strings.Contains(err.Error(), "prebuilt") {
		t.Fatal("accepted stale executable without source build inputs", err)
	}
	if _, _, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "../outside"}, config); err == nil {
		t.Fatal("built outside the audited application")
	}
}

func runtimeBuildFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "Audited fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(output))
		}
	}
	return root
}

func TestGoBuildRejectsIgnoredInputsAndExternalLocalReplace(t *testing.T) {
	config := RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
	t.Run("ignored_go", func(t *testing.T) {
		root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\n", "main.go": "package main\nfunc main(){println(message())}\n", ".gitignore": "generated.go\n"})
		if err := os.WriteFile(filepath.Join(root, "generated.go"), []byte("package main\nfunc message() string {return \"unbound generated source\"}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, config); err == nil {
			cleanup()
			t.Fatal("compiled ignored Go source absent from audited inventory")
		}
	})
	t.Run("ignored_embed", func(t *testing.T) {
		root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\n", "main.go": "package main\nimport _ \"embed\"\n//go:embed data.txt\nvar data string\nfunc main(){println(data)}\n", ".gitignore": "data.txt\n"})
		if err := os.WriteFile(filepath.Join(root, "data.txt"), []byte("unbound input"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, config); err == nil {
			cleanup()
			t.Fatal("compiled ignored embedded input absent from audited inventory")
		}
	})
	t.Run("external_replace", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "go.mod"), []byte("module example.test/dependency\n\ngo 1.26.0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "value.go"), []byte("package dependency\nfunc Value() string {return \"unbound local source\"}\n"), 0600); err != nil {
			t.Fatal(err)
		}
		root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\nrequire example.test/dependency v0.0.0\nreplace example.test/dependency => " + filepath.ToSlash(outside) + "\n", "main.go": "package main\nimport \"example.test/dependency\"\nfunc main(){println(dependency.Value())}\n"})
		if _, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, config); err == nil {
			cleanup()
			t.Fatal("compiled external local replacement absent from audited source")
		}
	})
}

func TestGoBuildIgnoresAmbientWorkspaceAndFlags(t *testing.T) {
	config := RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
	files := map[string]string{"go.mod": "module application\n\ngo 1.26.0\n", "main.go": "package main\nimport \"fmt\"\nfunc main(){fmt.Print(message())}\n", "default.go": "//go:build !unbound\n\npackage main\nfunc message() string {return \"audited default\"}\n", "tagged.go": "//go:build unbound\n\npackage main\nfunc message() string {return \"ambient flags\"}\n"}
	for _, mode := range []string{"ancestor_workspace", "explicit_workspace", "goflags", "goenv"} {
		t.Run(mode, func(t *testing.T) {
			root := runtimeBuildFixture(t, files)
			switch mode {
			case "ancestor_workspace":
				work := filepath.Join(filepath.Dir(root), "go.work")
				if err := os.WriteFile(work, []byte("go 1.26.0\nuse ./not-the-audited-module\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "explicit_workspace":
				work := filepath.Join(t.TempDir(), "go.work")
				if err := os.WriteFile(work, []byte("go 1.26.0\nuse ./not-the-audited-module\n"), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GOWORK", work)
			case "goflags":
				t.Setenv("GOFLAGS", "-tags=unbound")
			case "goenv":
				env := filepath.Join(t.TempDir(), "goenv")
				if err := os.WriteFile(env, []byte("GOFLAGS=-tags=unbound\n"), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("GOFLAGS", "")
				t.Setenv("GOENV", env)
			}
			app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, config)
			if err != nil {
				t.Fatal("ambient Go configuration changed audited build", err)
			}
			defer cleanup()
			output, err := exec.Command(app.Command[0], app.Command[1:]...).CombinedOutput()
			if err != nil || string(output) != "audited default" {
				t.Fatal("ambient flags changed application", string(output), err)
			}
		})
	}
}

func TestLocalGoBuildPreservesApplicationArguments(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\n", "main.go": "package main\nimport (\"fmt\";\"os\";\"strings\")\nfunc main(){fmt.Print(strings.Join(os.Args[1:],\"|\"))}\n"})
	app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: ".", Command: []string{"old-executable", "--sample", "two words"}}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	output, err := exec.Command(app.Command[0], app.Command[1:]...).CombinedOutput()
	if err != nil || string(output) != "--sample|two words" {
		t.Fatal("discarded declared application arguments", string(output), err)
	}
}

func TestGoBuildKeepsDeclaredTransportAndInternalModuleInputs(t *testing.T) {
	tool := filepath.Join(runtime.GOROOT(), "bin", "go")
	t.Run("configured_proxy", func(t *testing.T) {
		config := filepath.Join(t.TempDir(), "goenv")
		route := "https://route-user:route-password@proxy.example.invalid"
		if err := os.WriteFile(config, []byte("GOPROXY="+route+"\nGOPRIVATE=corp.example/*\nGOFLAGS=-tags=unbound\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOENV", config)
		t.Setenv("GOPROXY", "")
		t.Setenv("GOPRIVATE", "")
		environment, err := auditedGoEnvironment(context.Background(), tool)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]string{}
		for _, entry := range environment {
			name, value, _ := strings.Cut(entry, "=")
			values[name] = value
		}
		if values["GOPROXY"] != route || values["GOPRIVATE"] != "corp.example/*" || values["GOENV"] != "off" || strings.TrimSpace(values["GOFLAGS"]) != "" || values["GOWORK"] != "off" {
			t.Fatal("effective dependency routing or controlled compiler selectors changed")
		}
		diagnostic := redactGoDiagnostic("fetch failed at "+route+"/module: route-password", environment)
		if strings.Contains(diagnostic, "route-password") || strings.Contains(diagnostic, "route-user") {
			t.Fatal("credential-bearing dependency route reached diagnostics")
		}
	})
	t.Run("internal_replace", func(t *testing.T) {
		root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\nrequire example.test/shared v0.0.0\nreplace example.test/shared => ./shared\n", "main.go": "package main\nimport \"example.test/shared\"\nfunc main(){println(shared.Value())}\n", "shared/go.mod": "module example.test/shared\n\ngo 1.26.0\n", "shared/value.go": "package shared\nfunc Value() string {return \"audited local module\"}\n"})
		app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: tool})
		if err != nil {
			t.Fatal("rejected inventoried local module", err)
		}
		defer cleanup()
		if app.artifact == "" {
			t.Fatal("missing built artifact")
		}
	})
}

func TestGoBuildUsesInventoriedVendorInputs(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{
		"go.mod":                              "module application\n\ngo 1.26.0\nrequire example.test/shared v1.0.0\n",
		"main.go":                             "package main\nimport (\"fmt\";\"example.test/shared\")\nfunc main(){fmt.Print(shared.Value())}\n",
		"vendor/modules.txt":                  "# example.test/shared v1.0.0\n## explicit; go 1.26.0\nexample.test/shared\n",
		"vendor/example.test/shared/value.go": "package shared\nfunc Value() string {return \"audited vendor dependency\"}\n",
	})
	app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	output, err := exec.Command(app.Command[0], app.Command[1:]...).CombinedOutput()
	if err != nil || string(output) != "audited vendor dependency" {
		t.Fatal("did not build the inventoried vendor source", string(output), err)
	}
}

func TestGoBuildRejectsReportMetadataAsCompiledSource(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\n", "main.go": "package main\nimport _ \"embed\"\n//go:embed .observe/data.txt\nvar data string\nfunc main(){println(data)}\n", ".observe/data.txt": "unbound report metadata"})
	if _, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}); err == nil {
		cleanup()
		t.Fatal("compiled report data deliberately excluded from code identity")
	}
}
