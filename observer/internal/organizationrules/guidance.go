package organizationrules

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
	"unicode/utf8"
)

type GuidanceEvidence struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Quote string `json:"quote"`
}

type GuidanceAssessment struct {
	ID       string             `json:"id"`
	Text     string             `json:"text"`
	Review   string             `json:"review"`
	Status   string             `json:"status"`
	Reason   string             `json:"reason"`
	Evidence []GuidanceEvidence `json:"evidence"`
	Bindings Bindings           `json:"bindings"`
	Attempts []GuidanceAttempt  `json:"attempts,omitempty"`
}

type GuidanceAttempt struct {
	Status   string             `json:"status"`
	Reason   string             `json:"reason"`
	Evidence []GuidanceEvidence `json:"evidence"`
	Bindings Bindings           `json:"bindings"`
	At       time.Time          `json:"at"`
}

func guidanceSource(ctx context.Context, directory string) (map[string]string, error) {
	names, err := SourceFiles(ctx, directory)
	if err != nil {
		return nil, errors.New("source inventory unavailable")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files := map[string]string{}
	size := 0
	for _, name := range names {
		if name == "" || excludedSourcePath(name) {
			continue
		}
		entry, err := root.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, errors.New("source path could not be read safely")
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			info, excluded, err := SourceFileInfo(root, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, errors.New("source link could not be read safely")
			}
			if excluded || info.IsDir() {
				continue
			}
		}
		info, err := root.Stat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, errors.New("source path could not be read safely")
		}
		if !info.Mode().IsRegular() || info.Size() > MaxBytes {
			return nil, errors.New("source includes unsupported or oversized files; review is unfinished")
		}
		file, err := root.Open(name)
		if err != nil {
			return nil, errors.New("source could not be read")
		}
		data, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
		file.Close()
		if err != nil {
			return nil, errors.New("source could not be read")
		}
		if len(data) > MaxBytes {
			return nil, errors.New("source file exceeds review limit")
		}
		if !utf8.Valid(data) {
			return nil, errors.New("source includes binary content; review is unfinished")
		}
		size += len(data)
		if size > MaxDocumentBytes || len(files) >= 256 {
			return nil, errors.New("source exceeds review limit; review is unfinished")
		}
		files[name] = string(data)
	}
	if len(files) == 0 {
		return nil, errors.New("no readable application source")
	}
	return files, nil
}
