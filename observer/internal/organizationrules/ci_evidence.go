package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
)

type EvidenceFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// EvidenceSource hashes sorted source paths and contents. File permissions
// are excluded, as are reports; rules use rulesHash.
func EvidenceSource(ctx context.Context, directory string) ([]EvidenceFile, string, error) {
	names, err := SourceFiles(ctx, directory)
	if err != nil {
		return nil, "", err
	}
	sort.Strings(names)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	files := []EvidenceFile{}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || excludedSourcePath(name) || seen[name] {
			continue
		}
		seen[name] = true
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		entry := EvidenceFile{Path: name}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := root.Readlink(name)
			if err != nil {
				return nil, "", err
			}
			hash, err := digestLinkedSource(root, name)
			if err != nil {
				return nil, "", fmt.Errorf("source link %s: %w", name, err)
			}
			entry.SHA256 = Digest([]byte(link + "\x00" + hash))
		} else {
			_, excluded, err := SourceFileInfo(root, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, "", err
			}
			if excluded {
				continue
			}
			if !info.Mode().IsRegular() || info.Size() > 64<<20 {
				return nil, "", fmt.Errorf("source %s must be a regular file of at most 64 MiB", name)
			}
			data, err := root.ReadFile(name)
			if err != nil {
				return nil, "", err
			}
			entry.SHA256 = Digest(data)
		}
		files = append(files, entry)
		if len(files) > 100000 {
			return nil, "", errors.New("source inventory exceeds 100000 files")
		}
	}
	data, err := json.Marshal(files)
	return files, Digest(data), err
}
