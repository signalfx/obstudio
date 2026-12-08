package skillpackage

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

var projectTargets = map[string]string{
	"claude-code": ".claude/skills",
	"cursor":      ".cursor/skills",
	"codex":       ".agents/skills",
}

type TargetResult struct {
	Target     string `json:"target"`
	Status     string `json:"status"`
	SkillsPath string `json:"skillsPath,omitempty"`
	Error      string `json:"error,omitempty"`
}

type InstallResult struct {
	Status           string         `json:"status"`
	Project          string         `json:"project"`
	RulesPath        string         `json:"rulesPath"`
	RulesHash        string         `json:"rulesHash"`
	PackageRulesHash string         `json:"packageRulesHash"`
	RulesAction      string         `json:"rulesAction"`
	Targets          []TargetResult `json:"targets"`
}

type rulesOrigin struct {
	Kind string `json:"kind"`
	Hash string `json:"sha256"`
}

// Import validates first, then explicitly replaces the project's one active rules file.
func Import(project string, data []byte) (*organizationrules.File, string, error) {
	return importRules(project, data, nil)
}

// ImportIfHash prevents a draft from replacing rules edited since it was opened.
// The comparison shares the import/install file lock, including CLI writers.
func ImportIfHash(project string, data []byte, expected string) (*organizationrules.File, string, error) {
	return importRules(project, data, &expected)
}

var ErrRulesChanged = errors.New("Studio rules changed since this draft was opened; download your draft and reopen the saved rules")

func importRules(project string, data []byte, expected *string) (*organizationrules.File, string, error) {
	return importRulesWithSettings(project, data, expected, nil, atomicWrite)
}

// ImportLocal selects local mode and replaces rules in the same rollback batch.
func ImportLocal(project string, data []byte) (*organizationrules.File, string, error) {
	return importLocal(project, data, nil, atomicWrite)
}

// ImportLocalIfHash selects local rules only if the saved file is unchanged.
func ImportLocalIfHash(project string, data []byte, expected string) (*organizationrules.File, string, error) {
	return importLocal(project, data, &expected, atomicWrite)
}

func importLocal(project string, data []byte, expected *string, write func(*os.Root, string, *Entry) error) (*organizationrules.File, string, error) {
	var file *organizationrules.File
	var name string
	err := organizationrules.NewWorkspace(project).UpdateSource(organizationrules.SourceConfig{Mode: "local"}, func(path string, settings []byte) error {
		var err error
		file, name, err = importRulesWithSettings(project, data, expected, map[string]*Entry{path: {Data: settings, Mode: 0600}}, write)
		return err
	})
	return file, name, err
}

func importRulesWithSettings(project string, data []byte, expected *string, settings map[string]*Entry, write func(*os.Root, string, *Entry) error) (*organizationrules.File, string, error) {
	file, err := organizationrules.Validate(data)
	if err != nil {
		return nil, "", err
	}
	root, absolute, err := openProject(project)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	unlock, err := lockProject(root)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	if expected != nil {
		current, err := readOptional(root, organizationrules.ProjectPath)
		if err != nil {
			return nil, "", err
		}
		hash := ""
		if current != nil {
			hash = organizationrules.Digest(current.Data)
		}
		if hash != *expected {
			return nil, "", ErrRulesChanged
		}
	}
	origin, _ := json.Marshal(rulesOrigin{Kind: "import", Hash: file.Hash})
	updates := map[string]*Entry{organizationrules.ProjectPath: {Data: data, Mode: 0o644}, ".obstudio/rules-origin.json": {Data: append(origin, '\n'), Mode: 0o644}}
	for name, entry := range settings {
		updates[name] = entry
	}
	if err := writeBatch(root, updates, write); err != nil {
		return nil, "", err
	}
	return file, filepath.Join(absolute, filepath.FromSlash(organizationrules.ProjectPath)), nil
}

// Install changes project-local skill files, leaving the existing agent connection alone.
// A failed target is reported while later targets continue.
func Install(project string, pkg *Package, requested []string) (*InstallResult, error) {
	return install(project, pkg, requested, false)
}

// InstallReplacingRules explicitly selects the supplied rules while installing skills.
func InstallReplacingRules(project string, pkg *Package, requested []string) (*InstallResult, error) {
	return install(project, pkg, requested, true)
}

func install(project string, pkg *Package, requested []string, replaceRules bool) (*InstallResult, error) {
	if len(requested) == 0 {
		return nil, errors.New("select at least one installation target")
	}
	root, absolute, err := openProject(project)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	unlock, err := lockProject(root)
	if err != nil {
		return nil, err
	}
	defer unlock()
	incoming := pkg.Files["rules.yaml"].Data
	current, err := readOptional(root, organizationrules.ProjectPath)
	if err != nil {
		return nil, err
	}
	action := "installed"
	active := incoming
	if current != nil && replaceRules {
		action = "updated"
	} else if current != nil {
		if _, err := organizationrules.Validate(current.Data); err != nil {
			return nil, fmt.Errorf("current project rules: %w", err)
		}
		active = current.Data
		action = "preserved"
		originFile, err := readOptional(root, ".obstudio/rules-origin.json")
		if err != nil {
			return nil, err
		}
		if originFile != nil {
			var origin rulesOrigin
			if err := json.Unmarshal(originFile.Data, &origin); err != nil {
				return nil, fmt.Errorf("read rules ownership: %w", err)
			}
			if origin.Kind == "package" && origin.Hash == organizationrules.Digest(active) && !bytes.Equal(active, incoming) {
				active = incoming
				action = "updated"
			}
		}
	}
	var pendingRules map[string]*Entry
	if action != "preserved" {
		kind := "package"
		if replaceRules {
			kind = "import"
		}
		origin, _ := json.Marshal(rulesOrigin{Kind: kind, Hash: organizationrules.Digest(active)})
		pendingRules = map[string]*Entry{organizationrules.ProjectPath: {Data: active, Mode: 0o644}, ".obstudio/rules-origin.json": {Data: append(origin, '\n'), Mode: 0o644}}
	}
	result := &InstallResult{Status: "installed", Project: absolute, RulesPath: filepath.Join(absolute, filepath.FromSlash(organizationrules.ProjectPath)), PackageRulesHash: organizationrules.Digest(incoming), RulesAction: "not_installed"}
	if current != nil {
		result.RulesHash = organizationrules.Digest(current.Data)
		result.RulesAction = "preserved"
	}
	var failures []error
	seen := map[string]bool{}
	for _, target := range requested {
		if seen[target] {
			continue
		}
		seen[target] = true
		directory, ok := projectTargets[target]
		status := TargetResult{Target: target, Status: "installed"}
		if !ok {
			status.Status = "failed"
			status.Error = "package installation supports claude-code, cursor and codex"
		} else {
			status.SkillsPath = filepath.Join(absolute, filepath.FromSlash(directory))
			if err := installTarget(root, directory, target, pkg, pendingRules); err != nil {
				status.Status = "failed"
				status.Error = err.Error()
			} else {
				result.RulesHash = organizationrules.Digest(active)
				result.RulesAction = action
				pendingRules = nil
			}
		}
		if status.Status == "failed" {
			result.Status = "failed"
			failures = append(failures, fmt.Errorf("%s: %s", target, status.Error))
		}
		result.Targets = append(result.Targets, status)
	}
	return result, errors.Join(failures...)
}

func installTarget(root *os.Root, directory, target string, pkg *Package, rules map[string]*Entry) error {
	ledgerName := ".obstudio/skills-" + target + ".json"
	previous, err := readOptional(root, ledgerName)
	if err != nil {
		return err
	}
	owned := map[string]FileInfo{}
	if previous != nil {
		if err := json.Unmarshal(previous.Data, &owned); err != nil {
			return fmt.Errorf("read installation ownership: %w", err)
		}
	}
	files := map[string]*Entry{}
	newOwnership := map[string]FileInfo{}
	for name, entry := range pkg.Files {
		if !strings.HasPrefix(name, "skills/") {
			continue
		}
		name = path.Join(directory, strings.TrimPrefix(name, "skills/"))
		copy := entry
		files[name] = &copy
		newOwnership[name] = FileInfo{SHA256: organizationrules.Digest(entry.Data), Mode: uint32(entry.Mode)}
	}
	for name := range owned {
		if err := validPath(name); err != nil {
			return err
		}
		if !strings.HasPrefix(name, directory+"/") {
			return fmt.Errorf("ownership path is outside this target: %s", name)
		}
		if _, keep := files[name]; !keep {
			files[name] = nil
		}
	}
	before, _, err := batchSnapshot(root, files)
	if err != nil {
		return err
	}
	for name := range files {
		current := before[name]
		if current == nil {
			continue
		}
		info, managed := owned[name]
		if !managed || info.SHA256 != organizationrules.Digest(current.Data) || !modeEqual(fs.FileMode(info.Mode), current.Mode) {
			return fmt.Errorf("preserving user-edited or unowned file %s", name)
		}
	}
	ledger, err := json.MarshalIndent(newOwnership, "", "  ")
	if err != nil {
		return err
	}
	files[ledgerName] = &Entry{Data: append(ledger, '\n'), Mode: 0o644}
	for name, entry := range rules {
		files[name] = entry
	}
	return writeBatch(root, files, atomicWrite)
}

func openProject(project string) (*os.Root, string, error) {
	absolute, err := filepath.Abs(project)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, "", fmt.Errorf("open project: %w", err)
	}
	return root, absolute, nil
}

func safePath(root *os.Root, name string) error {
	if !fs.ValidPath(name) || name == "." {
		return fmt.Errorf("invalid project path %q", name)
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		part := path.Join(parts[:i+1]...)
		info, err := root.Lstat(filepath.FromSlash(part))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("project path contains symlink %s", part)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("project path is not a directory: %s", part)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return fmt.Errorf("project path is not a regular file: %s", part)
		}
	}
	return nil
}

func readOptional(root *os.Root, name string) (*Entry, error) {
	if err := safePath(root, name); err != nil {
		return nil, err
	}
	file, err := root.Open(filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
		return nil, fmt.Errorf("unsupported project file %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("project file exceeds size limit: %s", name)
	}
	return &Entry{Data: data, Mode: info.Mode().Perm()}, nil
}

func atomicWrite(root *os.Root, name string, entry *Entry) error {
	if err := safePath(root, name); err != nil {
		return err
	}
	if entry == nil {
		if err := root.Remove(filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	directory := path.Dir(name)
	if err := root.MkdirAll(filepath.FromSlash(directory), 0o755); err != nil {
		return err
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	temporary := path.Join(directory, ".obstudio-"+hex.EncodeToString(nonce[:]))
	file, err := root.OpenFile(filepath.FromSlash(temporary), os.O_CREATE|os.O_EXCL|os.O_WRONLY, entry.Mode)
	if err != nil {
		return err
	}
	defer root.Remove(filepath.FromSlash(temporary))
	_, writeErr := file.Write(entry.Data)
	modeErr := file.Chmod(entry.Mode)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, modeErr, syncErr, closeErr); err != nil {
		return err
	}
	return root.Rename(filepath.FromSlash(temporary), filepath.FromSlash(name))
}

func modeEqual(a, b fs.FileMode) bool {
	if runtime.GOOS == "windows" {
		return a&0o200 == b&0o200
	}
	return (a&0o111 != 0) == (b&0o111 != 0)
}

// WriteArchive atomically publishes a completed ZIP without following an output symlink.
func WriteArchive(filename string, data []byte) error {
	absolute, err := filepath.Abs(filename)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(absolute))
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicWrite(root, filepath.Base(absolute), &Entry{Data: data, Mode: 0o644})
}

// Snapshot paths before mutation, including directory shapes that an owned update
// replaces. Every existing file below a replaced directory must be removed by
// this same batch; installTarget separately checks its ownership and contents.
func batchSnapshot(root *os.Root, updates map[string]*Entry) (map[string]*Entry, map[string]fs.FileMode, error) {
	before := map[string]*Entry{}
	directories := map[string]fs.FileMode{}
	for _, name := range sortedKeys(updates) {
		if !fs.ValidPath(name) || name == "." {
			return nil, nil, fmt.Errorf("invalid project path %q", name)
		}
		parts := strings.Split(name, "/")
		missing := false
		for index := range parts {
			part := path.Join(parts[:index+1]...)
			info, err := root.Lstat(filepath.FromSlash(part))
			if errors.Is(err, fs.ErrNotExist) {
				missing = true
				break
			}
			if err != nil {
				return nil, nil, err
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				return nil, nil, fmt.Errorf("project path contains symlink %s", part)
			}
			if info.IsDir() {
				directories[part] = info.Mode()
				if index != len(parts)-1 {
					continue
				}
				if updates[name] == nil {
					return nil, nil, fmt.Errorf("owned file became a directory: %s", name)
				}
				err := fs.WalkDir(root.FS(), name, func(child string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if entry.IsDir() {
						info, err := entry.Info()
						if err != nil {
							return err
						}
						directories[child] = info.Mode()
						return nil
					}
					if value, removing := updates[child]; !removing || value != nil || !entry.Type().IsRegular() {
						return fmt.Errorf("preserving unowned or unsupported path %s", child)
					}
					return nil
				})
				if err != nil {
					return nil, nil, err
				}
				missing = true
				break
			}
			if index != len(parts)-1 {
				if value, removing := updates[part]; removing && value == nil && info.Mode().IsRegular() {
					missing = true
					break
				}
				return nil, nil, fmt.Errorf("project path is not a directory: %s", part)
			}
		}
		if missing {
			before[name] = nil
			continue
		}
		entry, err := readOptional(root, name)
		if err != nil {
			return nil, nil, err
		}
		before[name] = entry
	}
	return before, directories, nil
}

func removeEmptyTree(root *os.Root, name string) error {
	info, err := root.Lstat(filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("directory contains a file: %s", name)
	}
	file, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return err
	}
	entries, err := file.ReadDir(-1)
	file.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			return fmt.Errorf("preserving directory content %s", path.Join(name, entry.Name()))
		}
		if err := removeEmptyTree(root, path.Join(name, entry.Name())); err != nil {
			return err
		}
	}
	return root.Remove(filepath.FromSlash(name))
}

func writeBatch(root *os.Root, updates map[string]*Entry, write func(*os.Root, string, *Entry) error) error {
	before, directories, err := batchSnapshot(root, updates)
	if err != nil {
		return err
	}
	names := sortedKeys(updates)
	completed := []string{}
	rollback := func(cause error) error {
		failures := []error{cause}
		for i := len(completed) - 1; i >= 0; i-- {
			name := completed[i]
			if updates[name] != nil {
				if err := atomicWrite(root, name, nil); err != nil {
					failures = append(failures, err)
				}
			}
		}
		// Remove only new empty parents; existing directories and user content stay.
		for _, name := range names {
			for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
				if _, existed := directories[parent]; existed {
					break
				}
				if err := root.Remove(filepath.FromSlash(parent)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					break
				}
			}
		}
		for _, name := range sortedKeys(directories) {
			if _, err := root.Lstat(filepath.FromSlash(name)); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err := root.MkdirAll(filepath.FromSlash(name), directories[name]); err != nil {
				failures = append(failures, err)
			} else if err := root.Chmod(filepath.FromSlash(name), directories[name]); err != nil {
				failures = append(failures, err)
			}
		}
		for _, name := range names {
			if before[name] != nil {
				if err := atomicWrite(root, name, before[name]); err != nil {
					failures = append(failures, fmt.Errorf("restore %s: %w", name, err))
				}
			}
		}
		return errors.Join(failures...)
	}
	// Remove obsolete files before creating descendants or replacing directories.
	for i := len(names) - 1; i >= 0; i-- {
		name := names[i]
		if updates[name] != nil || before[name] == nil {
			continue
		}
		if err := write(root, name, nil); err != nil {
			return rollback(fmt.Errorf("remove %s: %w", name, err))
		}
		completed = append(completed, name)
	}
	for _, name := range names {
		if updates[name] == nil {
			continue
		}
		if _, wasDirectory := directories[name]; wasDirectory {
			if err := removeEmptyTree(root, name); err != nil {
				return rollback(err)
			}
		}
		if err := write(root, name, updates[name]); err != nil {
			return rollback(fmt.Errorf("write %s: %w", name, err))
		}
		completed = append(completed, name)
	}
	return nil
}

func lockProject(root *os.Root) (func(), error) {
	if err := safePath(root, ".obstudio/.skills.lock"); err != nil {
		return nil, err
	}
	if err := root.MkdirAll(".obstudio", 0o755); err != nil {
		return nil, err
	}
	file, err := root.OpenFile(filepath.FromSlash(".obstudio/.skills.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("project rules/skills are busy: %w", err)
	}
	return func() { file.Close() }, nil
}
