package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CodeIdentity hashes the source adapter's inventory and returns its revision.
// Git includes uncommitted and untracked nonignored files. Reports and active
// rules have separate bindings and do not invalidate the source identity.
func CodeIdentity(ctx context.Context, directory string) (string, string, error) {
	commit, err := sourceAdapter(ctx).Revision(ctx, directory)
	if err != nil {
		return "", "", err
	}
	if commit == "" {
		return "", "", errors.New("source adapter returned an empty revision")
	}
	_, code, err := EvidenceSource(ctx, directory)
	return code, commit, err
}

// Directory links bind their link text; the adapter inventories actual files.
// Following them again would include ignored output and permit recursive walks.
func digestLinkedSource(root *os.Root, name string) (string, error) {
	info, excluded, err := SourceFileInfo(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.IsDir() || excluded {
		return "", nil
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return "", errors.New("linked source must be a regular file of at most 64 MiB")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return "", err
	}
	return Digest(data), nil
}

// SourceFileInfo resolves inside root and identifies generated metadata targets.
func SourceFileInfo(root *os.Root, name string) (os.FileInfo, bool, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, false, err
	}
	base, err := filepath.EvalSymlinks(root.Name())
	if err != nil {
		return nil, false, err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return nil, false, err
	}
	relative, err := filepath.Rel(base, target)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, false, errors.New("linked source escapes application directory")
	}
	return info, excludedSourcePath(filepath.ToSlash(relative)), nil
}

func excludedSourcePath(name string) bool {
	for _, directory := range []string{".observe", ".obstudio", ".git"} {
		if name == directory || strings.HasPrefix(name, directory+"/") {
			return true
		}
	}
	return false
}

func MergeSection(path, section string, value any) error {
	data, err := ReadReport(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	document := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("read existing report: %w", err)
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	document[section] = encoded
	encoded, err = json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".organization-report-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(append(encoded, '\n')); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// Reports may contain earlier evidence, but application-owned links must not
// make a report update read private files or write outside its report directory.
func ReadReport(path string) ([]byte, error) {
	if info, err := os.Lstat(filepath.Dir(path)); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("report directory must not be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("report must be a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return os.ReadFile(path)
}
