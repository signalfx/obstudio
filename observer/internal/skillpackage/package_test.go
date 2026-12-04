package skillpackage

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func rules(owner string) []byte {
	return []byte("apiVersion: obstudio.rules/v1alpha2\nrules:\n  - id: OWNER-RULE\n    description: Service ownership\n    target: service\n    cases: [success]\n    check:\n      type: resource.attributes\n      signals: [traces]\n      attributes:\n        org.owner: {type: string, equals: " + owner + "}\n")
}

func source() fstest.MapFS {
	return fstest.MapFS{
		"demo/SKILL.md":          {Data: []byte("---\nname: demo\ndescription: Example skill\n---\nRead .obstudio/rules.yaml.\n")},
		"demo/scripts/check.sh":  {Data: []byte("#!/bin/sh\nexit 0\n"), Mode: 0o755},
		"demo/tests/private.txt": {Data: []byte("test-only")},
		"demo/.env":              {Data: []byte("local-only")},
		"references/shared.md":   {Data: []byte("shared reference")},
		"AGENTS.md":              {Data: []byte("repository instructions")},
	}
}

func archive(t *testing.T, src fstest.MapFS, owner string) []byte {
	t.Helper()
	data, err := Build(src, rules(owner), "test")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func parsed(t *testing.T, src fstest.MapFS, owner string) *Package {
	t.Helper()
	pkg, err := Read(archive(t, src, owner))
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

func TestPackageRoundTrip(t *testing.T) {
	first := archive(t, source(), "observe")
	if !bytes.Equal(first, archive(t, source(), "observe")) {
		t.Fatal("build was not deterministic")
	}
	pkg, err := Read(first)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkg.Manifest.Skills) != 1 || pkg.Manifest.Skills[0] != "demo" {
		t.Fatal(pkg.Manifest)
	}
	if string(pkg.Files["skills/demo/SKILL.md"].Data) != string(source()["demo/SKILL.md"].Data) {
		t.Fatal("skill content changed")
	}
	if pkg.Files["skills/demo/scripts/check.sh"].Mode != 0o755 {
		t.Fatal("executable mode lost")
	}
	if string(pkg.Files["skills/references/shared.md"].Data) != "shared reference" {
		t.Fatal("shared references missing")
	}
	for _, name := range []string{"AGENTS.md", "skills/demo/tests/private.txt", "skills/demo/.env"} {
		if _, exists := pkg.Files[name]; exists {
			t.Fatalf("development file packaged: %s", name)
		}
	}
}

func TestDirectSourceAndArchiveHaveTheSameContents(t *testing.T) {
	direct, err := FromSource(source(), rules("observe"), "test")
	if err != nil {
		t.Fatal(err)
	}
	packaged := parsed(t, source(), "observe")
	if !reflect.DeepEqual(direct, packaged) {
		t.Fatal("direct installation and archive installation received different content")
	}
	if _, exists := direct.Files["manifest.json"]; exists {
		t.Fatal("direct installation serialized an archive manifest")
	}
}

func TestBuildRejectsInvalidSources(t *testing.T) {
	for name, src := range map[string]fstest.MapFS{
		"empty":             {},
		"symlink":           {"demo/SKILL.md": {Data: []byte("x"), Mode: fs.ModeSymlink}},
		"bad name":          {"Demo/SKILL.md": {Data: []byte("x")}},
		"empty skill":       {"demo/SKILL.md": {}},
		"references file":   {"demo/SKILL.md": {Data: []byte("x")}, "references": {Data: []byte("not a directory")}},
		"oversized":         {"demo/SKILL.md": {Data: []byte("x")}, "demo/large.txt": {Data: make([]byte, maxFileBytes+1)}},
		"reserved filename": {"demo/SKILL.md": {Data: []byte("x")}, "demo/CON.txt": {Data: []byte("x")}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Build(src, rules("observe"), "test"); err == nil {
				t.Fatal("invalid source accepted")
			}
		})
	}
	if _, err := Build(source(), []byte("rules: []"), "test"); err == nil {
		t.Fatal("invalid rules accepted")
	}
}

func rewrite(t *testing.T, change func(map[string]Entry), rehash bool) []byte {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(archive(t, source(), "observe")), int64(len(archive(t, source(), "observe"))))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]Entry{}
	for _, file := range z.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		out.ReadFrom(r)
		r.Close()
		files[file.Name] = Entry{Data: out.Bytes(), Mode: file.Mode().Perm()}
	}
	change(files)
	if rehash {
		var manifest Manifest
		if err := json.Unmarshal(files["manifest.json"].Data, &manifest); err != nil {
			t.Fatal(err)
		}
		manifest.Files = map[string]FileInfo{}
		for name, entry := range files {
			if name != "manifest.json" {
				manifest.Files[name] = FileInfo{SHA256: organizationrules.Digest(entry.Data), Mode: uint32(entry.Mode)}
			}
		}
		encoded, _ := json.Marshal(manifest)
		files["manifest.json"] = Entry{Data: encoded, Mode: 0o644}
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, entry := range files {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(entry.Mode)
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(entry.Data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestReadRejectsUnsafePackages(t *testing.T) {
	cases := map[string]struct {
		change func(map[string]Entry)
		rehash bool
	}{
		"traversal":                    {func(f map[string]Entry) { f["../outside"] = Entry{Data: []byte("x"), Mode: 0o644} }, true},
		"backslash":                    {func(f map[string]Entry) { f[`skills\escape`] = Entry{Data: []byte("x"), Mode: 0o644} }, true},
		"symlink":                      {func(f map[string]Entry) { f["link"] = Entry{Data: []byte("outside"), Mode: fs.ModeSymlink | 0o777} }, true},
		"alias":                        {func(f map[string]Entry) { f["skills/demo/./alias"] = Entry{Mode: 0o644} }, true},
		"case collision":               {func(f map[string]Entry) { f["RULES.YAML"] = f["rules.yaml"] }, true},
		"hash mismatch":                {func(f map[string]Entry) { f["rules.yaml"] = Entry{Data: []byte("changed"), Mode: 0o644} }, false},
		"invalid rules with good hash": {func(f map[string]Entry) { f["rules.yaml"] = Entry{Data: []byte("rules: []"), Mode: 0o644} }, true},
		"unlisted content":             {func(f map[string]Entry) { f["arbitrary.txt"] = Entry{Data: []byte("x"), Mode: 0o644} }, true},
		"missing skill":                {func(f map[string]Entry) { delete(f, "skills/demo/SKILL.md") }, true},
		"missing manifest":             {func(f map[string]Entry) { delete(f, "manifest.json") }, false},
		"bad manifest":                 {func(f map[string]Entry) { f["manifest.json"] = Entry{Data: []byte("null"), Mode: 0o644} }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Read(rewrite(t, tc.change, tc.rehash)); err == nil {
				t.Fatal("unsafe package accepted")
			}
		})
	}
	if _, err := Read([]byte("not a ZIP")); err == nil {
		t.Fatal("non-ZIP accepted")
	}
	if _, err := Read(make([]byte, MaxArchiveBytes+1)); err == nil {
		t.Fatal("oversized ZIP accepted")
	}
}

func TestImportValidatesBeforeReplacing(t *testing.T) {
	project := t.TempDir()
	file, name, err := Import(project, rules("observe"))
	if err != nil {
		t.Fatal(err)
	}
	if file.Hash != organizationrules.Digest(rules("observe")) || name != filepath.Join(project, ".obstudio", "rules.yaml") {
		t.Fatal(file, name)
	}
	if _, _, err := Import(project, []byte("rules: []")); err == nil {
		t.Fatal("invalid import succeeded")
	}
	if got, _ := os.ReadFile(name); !bytes.Equal(got, rules("observe")) {
		t.Fatal("invalid import changed active rules")
	}
	if _, _, err := Import(project, rules("platform")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(name); !bytes.Equal(got, rules("platform")) {
		t.Fatal("explicit import did not select the new rules")
	}
}

func TestInstallPreservesUserFilesAndContinuesAfterMiddleFailure(t *testing.T) {
	project := t.TempDir()
	userFile := filepath.Join(project, ".cursor/skills/demo/SKILL.md")
	os.MkdirAll(filepath.Dir(userFile), 0o755)
	os.WriteFile(userFile, []byte("user content"), 0o644)
	settings := filepath.Join(project, ".cursor/mcp.json")
	os.WriteFile(settings, []byte(`{"keep":true}`), 0o644)
	result, err := Install(project, parsed(t, source(), "observe"), []string{"claude-code", "cursor", "codex"})
	if err == nil || len(result.Targets) != 3 {
		t.Fatalf("result=%#v err=%v", result, err)
	}
	for i, state := range []string{"installed", "failed", "installed"} {
		if result.Targets[i].Status != state {
			t.Fatal(result.Targets)
		}
	}
	if got, _ := os.ReadFile(userFile); string(got) != "user content" {
		t.Fatal("user skill overwritten")
	}
	if got, _ := os.ReadFile(settings); string(got) != `{"keep":true}` {
		t.Fatal("user settings changed")
	}
	for _, name := range []string{".claude/skills/demo/SKILL.md", ".agents/skills/demo/SKILL.md", organizationrules.ProjectPath} {
		if _, err := os.Stat(filepath.Join(project, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRulesUpdateRespectsImportsAndEdits(t *testing.T) {
	for _, mode := range []string{"unchanged package", "user edit", "explicit import"} {
		t.Run(mode, func(t *testing.T) {
			project := t.TempDir()
			if _, err := Install(project, parsed(t, source(), "observe"), []string{"claude-code"}); err != nil {
				t.Fatal(err)
			}
			active := filepath.Join(project, organizationrules.ProjectPath)
			want := rules("platform")
			if mode == "user edit" {
				want = append(rules("observe"), []byte("\n# user edit\n")...)
				os.WriteFile(active, want, 0o644)
			}
			if mode == "explicit import" {
				want = rules("observe")
				if _, _, err := Import(project, want); err != nil {
					t.Fatal(err)
				}
			}
			result, err := Install(project, parsed(t, source(), "platform"), []string{"claude-code", "cursor"})
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(active); !bytes.Equal(got, want) {
				t.Fatal("wrong active rules", string(got))
			}
			if result.RulesHash != organizationrules.Digest(want) {
				t.Fatal(result)
			}
		})
	}
}

func TestOwnedUpdatesAndRemovals(t *testing.T) {
	project := t.TempDir()
	first := source()
	if _, err := Install(project, parsed(t, first, "observe"), []string{"claude-code"}); err != nil {
		t.Fatal(err)
	}
	next := source()
	delete(next, "demo/scripts/check.sh")
	next["demo/SKILL.md"].Data = []byte("updated skill")
	if _, err := Install(project, parsed(t, next, "observe"), []string{"claude-code"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(project, ".claude/skills/demo/scripts/check.sh")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("retired owned file remains", err)
	}
	name := filepath.Join(project, ".claude/skills/demo/SKILL.md")
	os.WriteFile(name, []byte("user edit"), 0o644)
	if _, err := Install(project, parsed(t, first, "observe"), []string{"claude-code"}); err == nil {
		t.Fatal("user edit overwritten")
	}
	if got, _ := os.ReadFile(name); string(got) != "user edit" {
		t.Fatal("user edit lost")
	}
}

func TestSymlinkDestinationsAreRejected(t *testing.T) {
	for _, directory := range []string{".obstudio", ".claude"} {
		t.Run(directory, func(t *testing.T) {
			project, outside := t.TempDir(), t.TempDir()
			if err := os.Symlink(outside, filepath.Join(project, directory)); err != nil {
				t.Skip(err)
			}
			_, err := Install(project, parsed(t, source(), "observe"), []string{"claude-code"})
			if err == nil {
				t.Fatal("linked destination accepted")
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 0 {
				t.Fatal("wrote through a symlink")
			}
		})
	}
}

func TestWriteBatchRollsBack(t *testing.T) {
	project := t.TempDir()
	os.WriteFile(filepath.Join(project, "a"), []byte("before"), 0o644)
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	write := func(r *os.Root, name string, value *Entry) error {
		if name == "b" {
			return errors.New("injected write failure")
		}
		return atomicWrite(r, name, value)
	}
	err = writeBatch(root, map[string]*Entry{"a": {Data: []byte("after"), Mode: 0o644}, "b": {Data: []byte("new"), Mode: 0o644}}, write)
	if err == nil {
		t.Fatal("expected failure")
	}
	if got, _ := os.ReadFile(filepath.Join(project, "a")); string(got) != "before" {
		t.Fatal("rollback lost original file")
	}
	if _, err := os.Stat(filepath.Join(project, "b")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestProjectLockReleasedByClose(t *testing.T) {
	if runtime.GOOS == "js" || runtime.GOOS == "plan9" {
		t.Skip("no file locking")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	unlock, err := lockProject(root)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockProject(root); err == nil {
		second()
		t.Fatal("concurrent operation acquired lock")
	}
	unlock()
	third, err := lockProject(root)
	if err != nil {
		t.Fatal(err)
	}
	third()
}

func TestOutputSymlinkAndBadProjectAreSafe(t *testing.T) {
	project := t.TempDir()
	if _, _, err := Import(filepath.Join(project, "missing"), rules("observe")); err == nil {
		t.Fatal("missing project accepted")
	}
	if _, err := Install(project, parsed(t, source(), "observe"), nil); err == nil {
		t.Fatal("missing targets accepted")
	}
	if _, err := Install(project, parsed(t, source(), "observe"), []string{"unsupported"}); err == nil {
		t.Fatal("unsupported target accepted")
	}
	outside := filepath.Join(t.TempDir(), "keep.zip")
	os.WriteFile(outside, []byte("keep"), 0o644)
	linked := filepath.Join(project, "package.zip")
	if err := os.Symlink(outside, linked); err != nil {
		t.Skip(err)
	}
	if err := WriteArchive(linked, []byte("new")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(outside); string(got) != "keep" {
		t.Fatal("output link followed")
	}
}

func TestFailedTargetsPreserveActiveRules(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, target := range []string{"kiro", "cursor"} {
			name := target
			if existing {
				name += "-existing"
			} else {
				name += "-new"
			}
			t.Run(name, func(t *testing.T) {
				project := t.TempDir()
				if existing {
					if _, err := Install(project, parsed(t, source(), "before"), []string{"cursor"}); err != nil {
						t.Fatal(err)
					}
				}
				if target == "cursor" {
					conflict := filepath.Join(project, ".cursor/skills/demo/SKILL.md")
					if err := os.MkdirAll(filepath.Dir(conflict), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(conflict, []byte("user content"), 0644); err != nil {
						t.Fatal(err)
					}
				}
				names := []string{organizationrules.ProjectPath, ".obstudio/rules-origin.json"}
				before := map[string][]byte{}
				for _, name := range names {
					data, err := os.ReadFile(filepath.Join(project, name))
					if err != nil && !errors.Is(err, fs.ErrNotExist) {
						t.Fatal(err)
					}
					before[name] = data
				}
				result, err := Install(project, parsed(t, source(), "after"), []string{target})
				if err == nil || result == nil || result.Status != "failed" {
					t.Fatal(result, err)
				}
				wantHash := ""
				if existing {
					wantHash = organizationrules.Digest(before[organizationrules.ProjectPath])
				}
				if result.RulesHash != wantHash || result.RulesAction == "installed" || result.RulesAction == "updated" {
					t.Fatal("failed result claims a rules change", result)
				}
				for _, name := range names {
					data, err := os.ReadFile(filepath.Join(project, name))
					if before[name] == nil {
						if !errors.Is(err, fs.ErrNotExist) {
							t.Fatalf("failed target wrote %s: %v", name, err)
						}
					} else if err != nil || !bytes.Equal(data, before[name]) {
						t.Fatalf("failed target changed %s", name)
					}
				}
			})
		}
	}
}

func TestRulesCommitWithFirstSuccessfulTarget(t *testing.T) {
	project := t.TempDir()
	conflict := filepath.Join(project, ".cursor/skills/demo/SKILL.md")
	if err := os.MkdirAll(filepath.Dir(conflict), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conflict, []byte("user content"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := Install(project, parsed(t, source(), "selected"), []string{"cursor", "claude-code", "codex"})
	if err == nil || result == nil || len(result.Targets) != 3 {
		t.Fatal(result, err)
	}
	for index, want := range []string{"failed", "installed", "installed"} {
		if result.Targets[index].Status != want {
			t.Fatal(result.Targets)
		}
	}
	if data, err := os.ReadFile(filepath.Join(project, organizationrules.ProjectPath)); err != nil || !bytes.Equal(data, rules("selected")) {
		t.Fatal("successful target did not commit selected rules", err)
	}
	if data, err := os.ReadFile(conflict); err != nil || string(data) != "user content" {
		t.Fatal("failed target lost user content", err)
	}
}

func TestOwnedUpdatesCompareExecutableSemantics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix checkout modes")
	}
	for _, mode := range []fs.FileMode{0600, 0664} {
		t.Run(mode.String(), func(t *testing.T) {
			project := t.TempDir()
			if _, err := Install(project, parsed(t, source(), "observe"), []string{"claude-code"}); err != nil {
				t.Fatal(err)
			}
			skill := filepath.Join(project, ".claude/skills/demo/SKILL.md")
			script := filepath.Join(project, ".claude/skills/demo/scripts/check.sh")
			if err := os.Chmod(skill, mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(script, mode|0100); err != nil {
				t.Fatal(err)
			}
			next := source()
			next["demo/SKILL.md"] = &fstest.MapFile{Data: []byte("updated skill")}
			next["demo/scripts/check.sh"] = &fstest.MapFile{Data: []byte("#!/bin/sh\nexit 1\n"), Mode: 0755}
			if _, err := Install(project, parsed(t, next, "observe"), []string{"claude-code"}); err != nil {
				t.Fatal("checkout permissions blocked content-owned update", err)
			}
			if data, err := os.ReadFile(skill); err != nil || string(data) != "updated skill" {
				t.Fatal(string(data), err)
			}
			if err := os.Chmod(skill, 0755); err != nil {
				t.Fatal(err)
			}
			if _, err := Install(project, parsed(t, source(), "observe"), []string{"claude-code"}); err == nil {
				t.Fatal("user executable-bit change was overwritten")
			}
		})
	}
}

func TestImportIfHashInitialMatchingAndStale(t *testing.T) {
	project := t.TempDir()
	first, name, err := ImportIfHash(project, rules("first"), "")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := ImportIfHash(project, rules("second"), first.Hash)
	if err != nil {
		t.Fatal(err)
	}
	originPath := filepath.Join(project, ".obstudio/rules-origin.json")
	origin, err := os.ReadFile(originPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{"", first.Hash} {
		if _, _, err := ImportIfHash(project, rules("third"), stale); !errors.Is(err, ErrRulesChanged) {
			t.Fatal("stale import accepted", err)
		}
		if data, err := os.ReadFile(name); err != nil || !bytes.Equal(data, rules("second")) {
			t.Fatal("stale import changed rules", err)
		}
		if data, err := os.ReadFile(originPath); err != nil || !bytes.Equal(data, origin) {
			t.Fatal("stale import changed origin", err)
		}
	}
	if second.Hash != organizationrules.Digest(rules("second")) {
		t.Fatal(second)
	}
}
