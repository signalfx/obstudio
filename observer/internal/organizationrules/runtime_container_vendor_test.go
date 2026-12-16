package organizationrules

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestContainerOwnedSourceBindsVendoredAssemblyHeaders(t *testing.T) {
	image := containerProofImage(t)
	var instructions string
	switch runtime.GOARCH {
	case "arm64":
		instructions = "MOVD $ANSWER, R0\nMOVD R0, ret+0(FP)\nRET\n"
	case "amd64":
		instructions = "MOVQ $ANSWER, AX\nMOVQ AX, ret+0(FP)\nRET\n"
	default:
		t.Skip("actual assembly fixture supports arm64 and amd64")
	}
	for _, mode := range []string{"standard-header", "other-toolchain-header", "inventoried-nested-header", "ignored-nested-header", "external-header", "inactive-missing-header", "compiler-header-conditional", "platform-conditional"} {
		t.Run(mode, func(t *testing.T) {
			files := map[string]string{
				"go.mod":                                "module application\n\ngo 1.22.0\nrequire example.test/assembly v1.0.0\n",
				"main.go":                               "package main\nimport(\"fmt\";\"example.test/assembly\")\nfunc main(){fmt.Print(assembly.Answer())}\n",
				"vendor/modules.txt":                    "# example.test/assembly v1.0.0\n## explicit; go 1.22.0\nexample.test/assembly\n",
				"vendor/example.test/assembly/value.go": "package assembly\nfunc Answer() int64\n",
			}
			prefix := "#define ANSWER 41\n"
			if mode == "inactive-missing-header" {
				prefix = "#ifdef NEVER_DEFINED_OPTION\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n"
			} else if mode == "compiler-header-conditional" {
				prefix = "#ifndef NOSPLIT\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n"
			} else if mode == "platform-conditional" {
				prefix = "#ifndef GOOS_linux\n#include \"absent.h\"\n#endif\n#ifndef GOARCH_" + runtime.GOARCH + "\n#include \"absent.h\"\n#endif\n#define ANSWER 41\n"
			} else if mode == "other-toolchain-header" {
				prefix += "#include \"asm_amd64.h\"\n"
			} else if mode != "standard-header" {
				header := "headers/value.h"
				if mode == "external-header" {
					header = filepath.Join(t.TempDir(), "value.h")
					if err := os.WriteFile(header, []byte("#define ANSWER 41\n"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					files["vendor/example.test/assembly/headers/value.h"] = "#include \"headers/nested.h\"\n"
					if mode == "ignored-nested-header" {
						files[".gitignore"] = "vendor/example.test/assembly/headers/nested.h\n"
					} else {
						files["vendor/example.test/assembly/headers/nested.h"] = "#define ANSWER 41\n"
					}
				}
				prefix = "#include \"" + filepath.ToSlash(header) + "\"\n"
			}
			files["vendor/example.test/assembly/answer.s"] = "#include \"textflag.h\"\n" + prefix + "TEXT ·Answer(SB),NOSPLIT,$0-8\n" + instructions
			root := runtimeBuildFixture(t, files)
			if mode == "ignored-nested-header" {
				if err := os.WriteFile(filepath.Join(root, "vendor/example.test/assembly/headers/nested.h"), []byte("#define ANSWER 41\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			built, cleanup, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: ".", Image: image}, RuntimeConfig{Isolation: "container", TimeoutSeconds: 90})
			defer cleanup()
			if mode == "ignored-nested-header" || mode == "external-header" {
				want := "absent from audited inventory"
				if mode == "external-header" {
					want = "escapes audited source"
				}
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatal("unbound header did not block at its input boundary", err)
				}
				return
			}
			if err != nil {
				t.Fatal("selected container compiler headers rejected", err)
			}
			command, stop, err := built.container.command(context.Background(), built, nil, "none")
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			output, err := command.CombinedOutput()
			if err != nil || string(output) != "41" {
				t.Fatal("inventoried vendored assembly did not execute", string(output), err)
			}
		})
	}
}
