package organizationrules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestGoBuildDisablesCgoAndBlocksLocalNativeInputs(t *testing.T) {
	tool := filepath.Join(runtime.GOROOT(), "bin", "go")
	config := RuntimeConfig{TimeoutSeconds: 30, GoBinary: tool}
	t.Run("cgo-policy", func(t *testing.T) {
		t.Setenv("CGO_ENABLED", "1")
		environment, err := auditedGoEnvironment(context.Background(), tool)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(environment, "\n"), "CGO_ENABLED=0\n") {
			t.Fatal("audited build retained an ambient cgo compiler")
		}
	})
	t.Run("external-c-header", func(t *testing.T) {
		compiler, err := exec.LookPath("cc")
		if err != nil {
			t.Skip("actual cgo regression requires the platform C compiler")
		}
		t.Setenv("CC", compiler)
		header := filepath.Join(t.TempDir(), "value.h")
		if err := os.WriteFile(header, []byte("static int answer(void) { return 41; }\n"), 0600); err != nil {
			t.Fatal(err)
		}
		root := runtimeBuildFixture(t, map[string]string{"go.mod": "module native-fixture\n\ngo 1.26.0\n", "main.go": "package main\n/*\n#include \"" + filepath.ToSlash(header) + "\"\n*/\nimport \"C\"\nimport \"fmt\"\nfunc main(){fmt.Print(C.answer())}\n"})
		app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, config)
		if err == nil {
			defer cleanup()
			output, runErr := exec.Command(app.Command[0]).CombinedOutput()
			t.Fatalf("unbound external C header produced an application: output=%q error=%v", output, runErr)
		}
		if !strings.Contains(err.Error(), "CGO_ENABLED=0") {
			t.Fatal("cgo-only application did not explain the supported build mode", err)
		}
	})
	for _, mode := range []string{"outside-header", "ignored-header", "inventoried-header"} {
		t.Run(mode, func(t *testing.T) {
			var instructions string
			switch runtime.GOARCH {
			case "arm64":
				instructions = "MOVD $ANSWER, R0\nMOVD R0, ret+0(FP)\nRET\n"
			case "amd64":
				instructions = "MOVQ $ANSWER, AX\nMOVQ AX, ret+0(FP)\nRET\n"
			default:
				t.Skip("actual assembly fixture supports amd64 and arm64")
			}
			header := "value.h"
			files := map[string]string{"go.mod": "module native-fixture\n\ngo 1.26.0\n", "main.go": "package main\nimport \"fmt\"\nfunc answer() int64\nfunc main(){fmt.Print(answer())}\n"}
			if mode == "outside-header" {
				header = filepath.ToSlash(filepath.Join(t.TempDir(), "outside.h"))
				if err := os.WriteFile(header, []byte("#define ANSWER 41\n"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if mode == "ignored-header" {
				files[".gitignore"] = "value.h\n"
			} else {
				files[header] = "#define ANSWER 41\n"
			}
			files["answer.s"] = "#include \"textflag.h\"\n#include \"" + header + "\"\nTEXT ·answer(SB),NOSPLIT,$0-8\n" + instructions
			root := runtimeBuildFixture(t, files)
			if mode == "ignored-header" {
				if err := os.WriteFile(filepath.Join(root, header), []byte("#define ANSWER 41\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, config)
			if err == nil {
				defer cleanup()
				output, runErr := exec.Command(app.Command[0]).CombinedOutput()
				t.Fatalf("unbound local native input produced an application: output=%q error=%v", output, runErr)
			}
			if !strings.Contains(err.Error(), "native") && !strings.Contains(err.Error(), "absent from audited inventory") {
				t.Fatal("local native build did not explain its unsupported input", err)
			}
		})
	}
}

func TestGoBuildBindsVendoredAssemblyHeaders(t *testing.T) {
	var instructions string
	switch runtime.GOARCH {
	case "arm64":
		instructions = "MOVD $ANSWER, R0\nMOVD R0, ret+0(FP)\nRET\n"
	case "amd64":
		instructions = "MOVQ $ANSWER, AX\nMOVQ AX, ret+0(FP)\nRET\n"
	default:
		t.Skip("assembly fixture supports amd64 and arm64")
	}
	for _, mode := range []string{"standard-header", "commented-missing-header", "continued-macro", "triple-continued-macro", "quoted-comment-markers", "unclosed-comment", "generated-directive-in-unused-macro", "missing-header", "other-toolchain-header", "inventoried-nested-header", "leading-inventoried-nested-header", "paired-backslashes-inventoried-nested-header", "quartet-backslashes-inventoried-nested-header", "ignored-nested-header", "leading-ignored-nested-header", "paired-backslashes-ignored-nested-header", "quartet-backslashes-ignored-nested-header", "external-header", "leading-external-header", "paired-backslashes-external-header", "quartet-backslashes-external-header", "macro-inventoried-nested-header", "macro-ignored-nested-header", "macro-external-header", "hash-macro-inventoried-nested-header", "hash-macro-ignored-nested-header", "hash-macro-external-header"} {
		t.Run(mode, func(t *testing.T) {
			variant := mode
			for _, decoration := range []string{"leading-", "paired-backslashes-", "quartet-backslashes-", "hash-macro-", "macro-"} {
				variant = strings.TrimPrefix(variant, decoration)
			}
			files := map[string]string{"go.mod": "module application\n\ngo 1.26.0\nrequire example.test/assembly v1.0.0\n", "main.go": "package main\nimport (\"fmt\";\"example.test/assembly\")\nfunc main(){fmt.Print(assembly.Answer())}\n", "vendor/modules.txt": "# example.test/assembly v1.0.0\n## explicit; go 1.26.0\nexample.test/assembly\n", "vendor/example.test/assembly/value.go": "package assembly\nfunc Answer() int64\n"}
			header := ""
			prefix := "#define ANSWER 41\n"
			if variant == "commented-missing-header" {
				prefix = "/*\n#include \"obsolete.h\"\n*/\n#define ANSWER 41\n"
			} else if variant == "continued-macro" {
				prefix = "#define UNUSED \\\nMOVD $MISSING, R0\n#define ANSWER 41\n"
			} else if variant == "triple-continued-macro" {
				prefix = "#define UNUSED " + strings.Repeat("\\", 3) + "\nMOVD $MISSING, R0\n#define ANSWER 41\n"
			} else if variant == "quoted-comment-markers" {
				prefix = "#define UNUSED \"literal /* comment */ #include \\\"obsolete.h\\\"\"\n#define ANSWER 41\n"
			} else if variant == "generated-directive-in-unused-macro" {
				prefix = "#define UNUSED #include \"obsolete.h\"\n#define ANSWER 41\n"
			} else if variant == "unclosed-comment" {
				prefix = "/* unterminated\n"
			} else if variant == "missing-header" {
				prefix = "#include \"missing.h\"\n#define ANSWER 41\n"
			} else if variant == "other-toolchain-header" {
				prefix = "#include \"asm_amd64.h\"\n#define ANSWER 41\n"
			} else if variant != "standard-header" {
				header = "headers/value.h"
				prefix = ""
				if variant == "external-header" {
					header = filepath.ToSlash(filepath.Join(t.TempDir(), "value.h"))
					if err := os.WriteFile(header, []byte("#define ANSWER 41\n"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					files["vendor/example.test/assembly/"+header] = "#include \"headers/nested.h\"\n"
					files["vendor/example.test/assembly/headers/nested.h"] = "#define ANSWER 41\n"
					if variant == "ignored-nested-header" {
						files[".gitignore"] = "vendor/example.test/assembly/headers/nested.h\n"
					}
				}
				prefix = "#include \"" + header + "\"\n"
			}
			if strings.HasPrefix(mode, "macro-") {
				prefix = "#define LOAD " + strings.TrimSpace(prefix) + "\nLOAD\n"
			} else if strings.HasPrefix(mode, "hash-macro-") {
				prefix = "#define HASH #\nHASH " + strings.TrimPrefix(prefix, "#")
			}
			if strings.HasPrefix(mode, "leading-") {
				prefix = "/* include context */ " + prefix
			}
			if strings.HasPrefix(mode, "paired-backslashes-") {
				prefix = "#define UNUSED " + strings.Repeat("\\", 2) + "\n" + prefix
			} else if strings.HasPrefix(mode, "quartet-backslashes-") {
				prefix = "#define UNUSED " + strings.Repeat("\\", 4) + "\n" + prefix
			}
			files["vendor/example.test/assembly/answer.s"] = "#include \"textflag.h\"\n" + prefix + "TEXT ·Answer(SB),NOSPLIT,$0-8\n" + instructions
			ignored := files["vendor/example.test/assembly/headers/nested.h"]
			if variant == "ignored-nested-header" {
				delete(files, "vendor/example.test/assembly/headers/nested.h")
			}
			root := runtimeBuildFixture(t, files)
			if variant == "ignored-nested-header" {
				if err := os.WriteFile(filepath.Join(root, "vendor/example.test/assembly/headers/nested.h"), []byte(ignored), 0600); err != nil {
					t.Fatal(err)
				}
			}
			app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")})
			generatedDirective := strings.HasPrefix(mode, "macro-") || strings.HasPrefix(mode, "hash-macro-") || variant == "generated-directive-in-unused-macro"
			if generatedDirective || variant == "ignored-nested-header" || variant == "external-header" || variant == "missing-header" || variant == "unclosed-comment" {
				if err == nil {
					defer cleanup()
					output, runErr := exec.Command(app.Command[0]).CombinedOutput()
					t.Fatalf("unbound vendor assembly header built: output=%q, error=%v", output, runErr)
				}
				if generatedDirective && !strings.Contains(err.Error(), "macro-generated preprocessor directives are unsupported") {
					t.Fatal("generated directive did not explain the unsupported build input", err)
				}
				if variant == "unclosed-comment" && !strings.Contains(err.Error(), "read vendored assembly") {
					t.Fatal("malformed assembly did not report the source parsing failure", err)
				}
				return
			}
			if err != nil {
				t.Fatal("inventoried vendored assembly rejected", err)
			}
			defer cleanup()
			output, err := exec.Command(app.Command[0]).CombinedOutput()
			if err != nil || string(output) != "41" {
				t.Fatal("vendored assembly not executed", string(output), err)
			}
		})
	}
}

func TestGoAssemblyMacrosUseSelectedToolchainFacts(t *testing.T) {
	cases := []struct {
		name, version, arch, feature, value string
		want                                []string
		invalid                             bool
	}{
		{name: "amd64", version: "go1.27.2", arch: "amd64", feature: "GOAMD64", value: "v2", want: []string{"GOAMD64_v2"}},
		{name: "arm", version: "go1.27.2", arch: "arm", feature: "GOARM", value: "6,hardfloat", want: []string{"GOARM_5", "GOARM_6"}},
		{name: "ppc", version: "go1.27.2", arch: "ppc64le", feature: "GOPPC64", value: "power9", want: []string{"GOPPC64_power8", "GOPPC64_power9"}},
		{name: "legacy-arm64", version: "go1.22.12", arch: "arm64"},
		{name: "baseline-arm64", version: "go1.27.2", arch: "arm64", feature: "GOARM64", value: "v8.0"},
		{name: "arm64-lse", version: "go1.27.2", arch: "arm64", feature: "GOARM64", value: "v8.0,crypto,lse", want: []string{"GOARM64_LSE"}},
		{name: "arm64-version", version: "go1.27.2", arch: "arm64", feature: "GOARM64", value: "v9.0", want: []string{"GOARM64_LSE"}},
		{name: "legacy-riscv", version: "go1.22.12", arch: "riscv64"},
		{name: "riscv", version: "go1.27.2", arch: "riscv64", feature: "GORISCV64", value: "rva20u64", want: []string{"GORISCV64_rva20u64"}},
		{name: "missing-version", arch: "arm64", invalid: true},
		{name: "missing-feature", version: "go1.27.2", arch: "arm64", invalid: true},
		{name: "unknown-architecture", version: "go1.27.2", arch: "unknown", invalid: true},
		{name: "unknown-arm-feature", version: "go1.27.2", arch: "arm", feature: "GOARM", value: "unknown", invalid: true},
		{name: "unknown-ppc-feature", version: "go1.27.2", arch: "ppc64", feature: "GOPPC64", value: "unknown", invalid: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			settings := map[string]string{"GOVERSION": test.version, "GOOS": "linux", "GOARCH": test.arch}
			if test.feature != "" {
				settings[test.feature] = test.value
			}
			macros, err := goAssemblyMacros(settings)
			if test.invalid {
				if err == nil {
					t.Fatal("incomplete compiler facts were guessed", macros)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]bool{"GOOS_linux": true, "GOARCH_" + test.arch: true}
			for _, name := range test.want {
				want[name] = true
			}
			if !reflect.DeepEqual(macros, want) {
				t.Fatal("assembler definitions differ from selected Go facts", macros, want)
			}
		})
	}
}

func TestGoBuildEvaluatesVendoredAssemblyConditions(t *testing.T) {
	var instructions string
	switch runtime.GOARCH {
	case "arm64":
		instructions = "MOVD $ANSWER, R0\nMOVD R0, ret+0(FP)\nRET\n"
	case "amd64":
		instructions = "MOVQ $ANSWER, AX\nMOVQ AX, ret+0(FP)\nRET\n"
	default:
		t.Skip("fixture supports amd64 and arm64")
	}
	cases := []struct{ name, prefix, blocked string }{
		{"inactive-ifdef", "#ifdef NEVER_DEFINED_OPTION\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n", ""},
		{"inactive-macro-continuation", "#ifdef NEVER_DEFINED_OPTION\n#define UNUSED \\\n#endif\n#define ANSWER 41\n", ""},
		{"inactive-ifndef", "#define PRESENT 1\n#ifndef PRESENT\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n", ""},
		{"nested-inactive", "#ifdef NEVER_DEFINED_OPTION\n#ifndef OTHER\n#include \"absent.h\"\n#else\n#include \"also-absent.h\"\n#endif\n#endif\n#define ANSWER 41\n", ""},
		{"active-else", "#ifdef NEVER_DEFINED_OPTION\n#include \"absent.h\"\n#else\n#include \"headers/value.h\"\n#endif\n", ""},
		{"defined-macro", "#define LOAD 1\n#ifdef LOAD\n#include \"headers/value.h\"\n#endif\n", ""},
		{"undefined-macro", "#define LOAD 1\n#undef LOAD\n#ifdef LOAD\n#include \"absent.h\"\n#else\n#include \"headers/value.h\"\n#endif\n", ""},
		{"header-defines-macro", "#include \"headers/flags.h\"\n#ifdef LOAD\n#include \"headers/value.h\"\n#else\n#include \"absent.h\"\n#endif\n", ""},
		{"compiler-header-defines-macro", "#ifndef NOSPLIT\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n", ""},
		{"selected-platform", "#ifndef GOARCH_" + runtime.GOARCH + "\n#include \"absent.h\"\n#endif\n#ifndef GOOS_" + runtime.GOOS + "\n#include \"also-absent.h\"\n#endif\n#define ANSWER 41\n", ""},
		{"header-macro-without-final-newline", "#include \"headers/without-newline.h\"\n\n", ""},
		{"header-include-without-final-newline", "#include \"headers/include-without-newline.h\"\n\n", ""},
		{"empty-macro-at-eof", "#define ANSWER 41\n", ""},
		{"guarded-self-include", "#include \"headers/guard.h\"\n", ""},
		{"package-directory-precedence", "#include \"headers/from-package.h\"\n", ""},
		{"active-missing-header", "#define LOAD 1\n#ifdef LOAD\n#include \"absent.h\"\n#endif\n", "header is unavailable"},
		{"active-ignored-header", "#define LOAD 1\n#ifdef LOAD\n#include \"headers/ignored.h\"\n#endif\n", "absent from audited inventory"},
		{"repeat-header-with-new-definition", "#include \"headers/repeated.h\"\n#define LOAD 1\n#include \"headers/repeated.h\"\n", "absent from audited inventory"},
		{"middle-dot-macro-names", "#define SELECTOR·DEFINED 1\n#ifdef SELECTOR·MISSING\n#include \"absent.h\"\n#else\n#include \"headers/value.h\"\n#endif\n", ""},
		{"middle-dot-active-external", "#define SELECTOR·DEFINED 1\n#ifndef SELECTOR·MISSING\n#include EXTERNAL\n#else\n#define ANSWER 41\n#endif\n", "escapes audited source"},
		{"division-slash-macro-names", "#define SELECTOR∕DEFINED 1\n#ifdef SELECTOR∕MISSING\n#include \"absent.h\"\n#else\n#include \"headers/value.h\"\n#endif\n", ""},
		{"division-slash-active-external", "#define SELECTOR∕DEFINED 1\n#ifndef SELECTOR∕MISSING\n#include EXTERNAL\n#else\n#define ANSWER 41\n#endif\n", "escapes audited source"},
		{"macro-spans-include-boundary", "#define LOAD 1\n#ifdef LOAD\n#include \"headers/unfinished.h\"\n#else\n#include EXTERNAL\n#endif\n", "macro-generated preprocessor directives are unsupported"},
		{"active-external-header", "#define LOAD 1\n#ifdef LOAD\n#include EXTERNAL\n#endif\n", "escapes audited source"},
		{"inactive-external-header", "#ifdef NEVER_DEFINED_OPTION\n#include EXTERNAL\n#endif\n#define ANSWER 41\n", ""},
		{"macros-reset-between-files", "#ifdef PREVIOUS_FILE\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n", ""},
		{"generated-header-known-definition", "#include \"go_asm.h\"\n#define LOAD 1\n#ifdef LOAD\n#include \"headers/value.h\"\n#endif\n", ""},
		{"generated-header-unresolved-definition", "#include \"go_asm.h\"\n#ifdef const_Generated\n#include \"headers/value.h\"\n#else\n#define ANSWER 41\n#endif\n", "unavailable generated compiler definitions"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			external := filepath.Join(t.TempDir(), "external.h")
			if err := os.WriteFile(external, []byte("#define ANSWER 41\n"), 0600); err != nil {
				t.Fatal(err)
			}
			prefix := strings.ReplaceAll(test.prefix, "EXTERNAL", strconv.Quote(filepath.ToSlash(external)))
			files := map[string]string{
				"go.mod":                                "module application\n\ngo 1.26.0\nrequire example.test/assembly v1.0.0\n",
				"main.go":                               "package main\nimport(\"fmt\";\"example.test/assembly\")\nfunc main(){fmt.Print(assembly.Answer())}\n",
				"vendor/modules.txt":                    "# example.test/assembly v1.0.0\n## explicit; go 1.26.0\nexample.test/assembly\n",
				"vendor/example.test/assembly/value.go": "package assembly\nfunc Answer() int64\nconst Generated=1\n",
				"vendor/example.test/assembly/answer.s": "#include \"textflag.h\"\n" + prefix + "TEXT ·Answer(SB),NOSPLIT,$0-8\n" + instructions,
				"vendor/example.test/assembly/headers/without-newline.h":         "#define ANSWER 41",
				"vendor/example.test/assembly/headers/include-without-newline.h": "#include \"headers/value.h\"",
				"vendor/example.test/assembly/headers/unfinished.h":              "#define UNUSED ",
				"vendor/example.test/assembly/headers/value.h":                   "#define ANSWER 41\n",
				"vendor/example.test/assembly/headers/flags.h":                   "#define LOAD 1\n",
				"vendor/example.test/assembly/headers/guard.h":                   "#ifndef GUARDED\n#define GUARDED 1\n#include \"headers/guard.h\"\n#define ANSWER 41\n#endif\n",
				"vendor/example.test/assembly/headers/from-package.h":            "#include \"leaf.h\"\n",
				"vendor/example.test/assembly/leaf.h":                            "#define ANSWER 41\n",
				"vendor/example.test/assembly/headers/leaf.h":                    "#include \"shadowed-absent.h\"\n",
				"vendor/example.test/assembly/headers/repeated.h":                "#ifdef LOAD\n#include \"headers/ignored.h\"\n#endif\n",
				".gitignore": "vendor/example.test/assembly/headers/ignored.h\n",
			}
			if test.name == "empty-macro-at-eof" {
				files["vendor/example.test/assembly/extra.s"] = "#define EMPTY"
			}
			if test.name == "macros-reset-between-files" {
				files["vendor/example.test/assembly/a.s"] = "#define PREVIOUS_FILE 1\n"
			}
			root := runtimeBuildFixture(t, files)
			if err := os.WriteFile(filepath.Join(root, "vendor/example.test/assembly/headers/ignored.h"), []byte("#define ANSWER 41\n"), 0600); err != nil {
				t.Fatal(err)
			}
			app, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")})
			defer cleanup()
			if test.blocked != "" {
				if err == nil {
					output, runErr := exec.Command(app.Command[0]).CombinedOutput()
					t.Fatalf("unbound conditional assembly built and ran: output=%q, error=%v", output, runErr)
				}
				if err == nil || !strings.Contains(err.Error(), test.blocked) {
					t.Fatal("assembly input did not block for the expected reason", err)
				}
				return
			}
			if err != nil {
				t.Fatal("valid conditional assembly rejected", err)
			}
			output, err := exec.Command(app.Command[0]).CombinedOutput()
			if err != nil || string(output) != "41" {
				t.Fatal("conditional assembly did not execute", string(output), err)
			}
		})
	}
}

func TestGoBuildDoesNotMislabelInspectionFailureAsCgo(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module application\n\ngo 1.26.0\n", "main.go": "package main\nimport \"missing.example/dependency\"\nfunc main(){}\n"})
	_, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "."}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")})
	defer cleanup()
	if err == nil || strings.Contains(err.Error(), "provide a pure Go package") || !strings.Contains(err.Error(), "missing.example/dependency") {
		t.Fatal("inspection failure lost its actual cause", err)
	}
}

func TestGoBuildVendoredSDKRuntime(t *testing.T) {
	if os.Getenv("OBSTUDIO_GO_CHI_RELEASE") != "1" {
		t.Skip("set OBSTUDIO_GO_CHI_RELEASE=1 for vendored SDK proof")
	}
	root := runtimeSDKFixture(t)
	tool := filepath.Join(runtime.GOROOT(), "bin", "go")
	environment, err := auditedGoEnvironment(context.Background(), tool)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(tool, "mod", "vendor")
	command.Dir = root
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal("vendor real SDK fixture", err, redactGoDiagnostic(string(output), environment))
	}
	file, inventory, bindings, _ := verificationFixture(t)
	inventory.Routes[0].Route = "/orders/{id}"
	bindings = runtimeSourceBindings(t, root, bindings)
	inventory.CodeHash = bindings.Code
	report := Plan(file, inventory, bindings)
	if err := RunChecks(context.Background(), root, &report, runtimeSDKInputs(nil), RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: tool}, nil); err != nil {
		t.Fatal(err)
	}
	report.Finish(bindings)
	if report.Status != "PASS" {
		for _, check := range report.Checks {
			t.Log(check.Rule.ID, check.Attempts)
		}
		t.Fatal("real vendored SDK application did not pass", report.Status)
	}
}

func TestControlledGoEnvironmentKeepsDependencySettingsAndDropsUnrelatedEnvironment(t *testing.T) {
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module environment-probe\n\ngo 1.26.0\n", "main.go": `package main
import ("os";"strings";"fmt")
func main() {
 for _,entry := range os.Environ() {
  if strings.HasSuffix(entry,"=test-only-rules-credential") || strings.HasPrefix(entry,"MiXeD_APP_HINT=") { fmt.Fprintln(os.Stderr,"unrelated environment reached tool");os.Exit(23) }
 }
 if os.Getenv("GOPRIVATE") != "modules.example/*" || os.Getenv("GIT_CONFIG_GLOBAL") == "" { os.Exit(24) }
 fmt.Print("{\"GOPRIVATE\":\"modules.example/*\"}")
}
`})
	executable := filepath.Join(t.TempDir(), "environment-probe")
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	build := exec.CommandContext(ctx, filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", executable, ".")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build tool probe: %v %s", err, output)
	}
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	for _, name := range []string{"rules_read_token", "Ci_Job_Token", "oBsTuDiO_RuLeS_TOKEN", "oBsTuDiO_CoNfLuEnCe_ToKeN", "aTlAsSiAn_ClIeNt_SeCrEt", "GITHUB_TOKEN", "UNRELATED_API_KEY"} {
		t.Setenv(name, "test-only-rules-credential")
	}
	t.Setenv("MiXeD_APP_HINT", "application-only")
	t.Setenv("GOPRIVATE", "modules.example/*")
	gitConfig := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "studio.test-private-module")
	t.Setenv("GIT_CONFIG_VALUE_0", "configured-private-module")
	environment, err := auditedGoEnvironment(ctx, executable)
	if err != nil {
		t.Fatal("retrieval credentials reached the actual tool launch", err)
	}
	values := map[string]string{}
	for _, entry := range environment {
		name, value, _ := strings.Cut(entry, "=")
		values[name] = value
	}
	if values["GOPRIVATE"] != "modules.example/*" || values["GIT_CONFIG_GLOBAL"] != gitConfig {
		t.Fatal("private module settings were lost before the build")
	}
	for _, name := range []string{"GITHUB_TOKEN", "UNRELATED_API_KEY", "MiXeD_APP_HINT"} {
		if _, ok := values[name]; ok {
			t.Fatalf("build still receives %s", name)
		}
	}
	git := exec.CommandContext(ctx, "git", "config", "--get", "studio.test-private-module")
	git.Dir, git.Env = root, environment
	if output, err := git.Output(); err != nil || strings.TrimSpace(string(output)) != "configured-private-module" {
		t.Fatalf("Git lost its command-scope module configuration: %v", err)
	}
	diagnostic := redactGoDiagnostic("proxy rejected test-proxy-credential", []string{"https_proxy=proxy-user:test-proxy-credential@proxy.example"})
	if strings.Contains(diagnostic, "test-proxy-credential") {
		t.Fatal("proxy credentials reached diagnostics")
	}
	for _, test := range []struct {
		message, entry, private string
	}{
		{"Git rejected configured-private-module", "GIT_CONFIG_VALUE_0=configured-private-module", "configured-private-module"},
		{"Git could not use the URL containing rewrite-test-credential", "GIT_CONFIG_KEY_0=url.https://user:rewrite-test-credential@git.example/.insteadOf", "rewrite-test-credential"},
	} {
		diagnostic = redactGoDiagnostic(test.message, []string{test.entry})
		if strings.Contains(diagnostic, test.private) {
			t.Fatal("private Git configuration reached diagnostics")
		}
	}
}

func TestControlledGoEnvironmentUsesNativeDefaultFeatureLevel(t *testing.T) {
	variable, feature, tag := "", "", ""
	switch runtime.GOARCH {
	case "arm64":
		variable, feature, tag = "GOARM64", "v9.0", "arm64.v9.0"
	case "amd64":
		variable, feature, tag = "GOAMD64", "v3", "amd64.v3"
	default:
		t.Skip("feature-level source contrast uses arm64 or amd64")
	}
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module feature-probe\n\ngo 1.26.0\n", "main.go": "package main\nfunc main(){}\n", "baseline.go": "//go:build !" + tag + "\n\npackage main\nconst selection=\"default\"\n", "high.go": "//go:build " + tag + "\n\npackage main\nconst selection=\"ambient\"\n"})
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	t.Setenv("GOENV", "off")
	t.Setenv(variable, feature)
	tool := filepath.Join(runtime.GOROOT(), "bin", "go")
	environment, err := auditedGoEnvironment(context.Background(), tool)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(tool, "list", "-f", "{{.GoFiles}}", ".")
	command.Dir = root
	command.Env = environment
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("inspect selected source: %v %s", err, output)
	}
	if !strings.Contains(string(output), "baseline.go") || strings.Contains(string(output), "high.go") {
		t.Fatalf("ambient feature selector changed inventoried source selection: %s", output)
	}
}
