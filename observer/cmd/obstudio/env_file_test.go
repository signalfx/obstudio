package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestEditorDefaultsFollowShellAndEnvFileSettings(t *testing.T) {
	for _, mode := range []string{"default-file", "explicit-file", "shell", "no-file"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			path := filepath.Join(home, ".obstudio", "env")
			t.Setenv("OBSTUDIO_ENV_FILE", "")
			if mode == "explicit-file" {
				path = filepath.Join(home, "custom.env")
				t.Setenv("OBSTUDIO_ENV_FILE", path)
			}
			contents := ""
			for _, suffix := range []string{"RULES_WORKSPACE_ROOT", "CODEX_PATH", "CLAUDE_PATH"} {
				key := "OBSTUDIO_" + suffix
				t.Setenv(key, "")
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
				t.Setenv("OBSTUDIO_EDITOR_DEFAULT_"+suffix, "editor-"+suffix)
				contents += fmt.Sprintf("%s=file-%s\n", key, suffix)
				if mode == "shell" {
					t.Setenv(key, "shell-"+suffix)
				}
			}
			if mode != "no-file" {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := loadConfiguredEnvFile(""); err != nil {
				t.Fatal(err)
			}
			if err := applyEditorEnvironmentDefaults(); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"RULES_WORKSPACE_ROOT", "CODEX_PATH", "CLAUDE_PATH"} {
				prefix := "file-"
				if mode == "shell" {
					prefix = "shell-"
				}
				if mode == "no-file" {
					prefix = "editor-"
				}
				if value := os.Getenv("OBSTUDIO_" + suffix); value != prefix+suffix {
					t.Fatal(mode, suffix, value)
				}
			}
		})
	}
}

func TestLoadEnvFileParsesEnvSyntax(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obstudio.env")
	if err := os.WriteFile(path, []byte(`
# comments and blank lines are ignored
OBSTUDIO_TEST_FLAG=true
export OBSTUDIO_TEST_NAME=us1
OBSTUDIO_TEST_TEXT="token with spaces"
OBSTUDIO_TEST_TIMEOUT='7s'
`), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	for _, key := range []string{"OBSTUDIO_TEST_FLAG", "OBSTUDIO_TEST_NAME", "OBSTUDIO_TEST_TEXT", "OBSTUDIO_TEST_TIMEOUT"} {
		_ = os.Unsetenv(key)
		t.Cleanup(func() {
			_ = os.Unsetenv(key)
		})
	}

	if err := loadEnvFile(path); err != nil {
		t.Fatalf("load env file: %v", err)
	}

	if got := os.Getenv("OBSTUDIO_TEST_FLAG"); got != "true" {
		t.Fatalf("OBSTUDIO_TEST_FLAG = %q", got)
	}
	if got := os.Getenv("OBSTUDIO_TEST_NAME"); got != "us1" {
		t.Fatalf("OBSTUDIO_TEST_NAME = %q", got)
	}
	if got := os.Getenv("OBSTUDIO_TEST_TEXT"); got != "token with spaces" {
		t.Fatalf("OBSTUDIO_TEST_TEXT = %q", got)
	}
	if got := os.Getenv("OBSTUDIO_TEST_TIMEOUT"); got != "7s" {
		t.Fatalf("OBSTUDIO_TEST_TIMEOUT = %q", got)
	}
}

func TestLoadEnvFileDoesNotOverrideExistingEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obstudio.env")
	if err := os.WriteFile(path, []byte("HOST=from-file\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	t.Setenv("HOST", "from-shell")

	if err := loadEnvFile(path); err != nil {
		t.Fatalf("load env file: %v", err)
	}
	if got := os.Getenv("HOST"); got != "from-shell" {
		t.Fatalf("HOST = %q, want from-shell", got)
	}
}

func TestLoadEnvFileDoesNotOverrideEmptyExistingEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obstudio.env")
	if err := os.WriteFile(path, []byte("WEAVER_PATH=/tmp/from-file\n"), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	t.Setenv("WEAVER_PATH", "")

	if err := loadEnvFile(path); err != nil {
		t.Fatalf("load env file: %v", err)
	}
	if got := os.Getenv("WEAVER_PATH"); got != "" {
		t.Fatalf("WEAVER_PATH = %q, want empty shell value", got)
	}
}

func TestLoadEnvFileKeepsFirstDuplicateValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obstudio.env")
	if err := os.WriteFile(path, []byte(`
HOST=us0
HOST=eu0
WEAVER_PATH=/tmp/first
WEAVER_PATH=/tmp/second
`), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	for _, key := range []string{"HOST", "WEAVER_PATH"} {
		key := key
		_ = os.Unsetenv(key)
		t.Cleanup(func() {
			_ = os.Unsetenv(key)
		})
	}

	if err := loadEnvFile(path); err != nil {
		t.Fatalf("load env file: %v", err)
	}

	if got := os.Getenv("HOST"); got != "us0" {
		t.Fatalf("HOST = %q, want us0", got)
	}
	if got := os.Getenv("WEAVER_PATH"); got != "/tmp/first" {
		t.Fatalf("WEAVER_PATH = %q, want /tmp/first", got)
	}
}

func TestLoadConfiguredEnvFileIgnoresMissingDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OBSTUDIO_ENV_FILE", "")

	if err := loadConfiguredEnvFile(""); err != nil {
		t.Fatalf("missing default env file should be ignored: %v", err)
	}
}

func TestLoadConfiguredEnvFileErrorsForMissingExplicitPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.env")

	if err := loadConfiguredEnvFile(path); err == nil {
		t.Fatal("expected missing explicit env file to fail")
	}
}

func TestParseEnvLineRejectsInvalidLine(t *testing.T) {
	if _, _, _, err := parseEnvLine("HOST"); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestEditorRulesRootUsesExplicitWorkspaceAfterEnvFile(t *testing.T) {
	for _, mode := range []string{"env-file-workspace", "shell-workspace", "explicit-rules"} {
		t.Run(mode, func(t *testing.T) {
			for _, key := range []string{"OBSTUDIO_WORKSPACE_ROOT", "OBSTUDIO_RULES_WORKSPACE_ROOT"} {
				t.Setenv(key, "")
				if err := os.Unsetenv(key); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("OBSTUDIO_EDITOR_DEFAULT_RULES_WORKSPACE_ROOT", t.TempDir())
			workspace := t.TempDir()
			path := filepath.Join(t.TempDir(), "startup.env")
			if err := os.WriteFile(path, []byte("OBSTUDIO_WORKSPACE_ROOT="+workspace+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			want := workspace
			if mode == "shell-workspace" {
				want = t.TempDir()
				t.Setenv("OBSTUDIO_WORKSPACE_ROOT", want)
			}
			if mode == "explicit-rules" {
				want = t.TempDir()
				t.Setenv("OBSTUDIO_RULES_WORKSPACE_ROOT", want)
			}
			if err := loadConfiguredEnvFile(path); err != nil {
				t.Fatal(err)
			}
			if err := applyEditorEnvironmentDefaults(); err != nil {
				t.Fatal(err)
			}
			if got := os.Getenv("OBSTUDIO_RULES_WORKSPACE_ROOT"); got != want {
				t.Fatalf("rules root = %q; want %q", got, want)
			}
		})
	}
}
