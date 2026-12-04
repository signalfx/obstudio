package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func digestLinkedSource(root *os.Root, name string, depth int) (string, error) {
	if depth > 32 {
		return "", errors.New("source symlink nesting exceeds 32 levels")
	}
	info, err := root.Stat(name)
	if err != nil {
		return "", err
	}
	if info.Mode().IsRegular() {
		if info.Size() > 64<<20 {
			return "", errors.New("linked source file exceeds 64 MiB")
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return "", err
		}
		return Digest(data), nil
	}
	if !info.IsDir() {
		return "", errors.New("linked source is not a regular file or directory")
	}
	dir, err := root.Open(name)
	if err != nil {
		return "", err
	}
	children, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return "", err
	}
	if len(children) > 10000 {
		return "", errors.New("linked source directory exceeds entry limit")
	}
	contents := map[string]string{}
	for _, child := range children {
		value, err := digestLinkedSource(root, filepath.Join(name, child.Name()), depth+1)
		if err != nil {
			return "", err
		}
		contents[child.Name()] = value
	}
	encoded, _ := json.Marshal(contents)
	return Digest(encoded), nil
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
