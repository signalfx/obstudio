// Package skillpackage builds and installs portable skills with one validated rules file.
package skillpackage

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

const (
	Format          = "obstudio.skills/v1"
	MaxArchiveBytes = 64 << 20
	maxFileBytes    = 8 << 20
	maxFiles        = 4096
)

type Entry struct {
	Data []byte
	Mode fs.FileMode
}

type FileInfo struct {
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}

type Manifest struct {
	Format        string              `json:"format"`
	StudioVersion string              `json:"studioVersion"`
	Rules         string              `json:"rules"`
	Skills        []string            `json:"skills"`
	Files         map[string]FileInfo `json:"files"`
}

type Package struct {
	Manifest Manifest
	Files    map[string]Entry
}

// FromSource validates and collects skills and rules for direct installation.
// It preserves skill content and shared references without creating an archive.
func FromSource(source fs.FS, rules []byte, version string) (*Package, error) {
	if _, err := organizationrules.Validate(rules); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(source, ".")
	if err != nil {
		return nil, err
	}
	files := map[string]Entry{"rules.yaml": {Data: rules, Mode: 0o644}}
	names := []string{}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("skill source contains symlink %s", entry.Name())
		}
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if entry.Name() == "references" {
			continue
		}
		children, err := fs.ReadDir(source, entry.Name())
		if err != nil {
			return nil, err
		}
		found := false
		for _, child := range children {
			if child.Name() == "SKILL.md" {
				if child.Type()&fs.ModeSymlink != 0 || !child.Type().IsRegular() {
					return nil, fmt.Errorf("SKILL.md must be a regular file in %s", entry.Name())
				}
				found = true
			}
		}
		if !found {
			continue
		}
		if !skillName(entry.Name()) {
			return nil, fmt.Errorf("invalid skill directory %q", entry.Name())
		}
		names = append(names, entry.Name())
	}
	if len(names) == 0 {
		return nil, errors.New("skills source contains no directories with SKILL.md")
	}
	roots := append(append([]string{}, names...), "references")
	total := len(rules)
	seen := map[string]bool{}
	for _, root := range roots {
		if info, err := fs.Stat(source, root); errors.Is(err, fs.ErrNotExist) && root == "references" {
			continue
		} else if err != nil {
			return nil, err
		} else if !info.IsDir() {
			return nil, fmt.Errorf("skill source %s must be a directory", root)
		}
		err := fs.WalkDir(source, root, func(name string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("skill source contains symlink %s", name)
			}
			if entry.IsDir() {
				if name != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "tests" || entry.Name() == "evals" || entry.Name() == "__pycache__") {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "AGENTS.md" || strings.HasSuffix(name, ".pyc") {
				return nil
			}
			if err := validPath(name); err != nil {
				return err
			}
			key := strings.ToLower(name)
			if seen[key] {
				return fmt.Errorf("case-colliding source path %s", name)
			}
			seen[key] = true
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Size() > maxFileBytes {
				return fmt.Errorf("unsupported skill file %s", name)
			}
			file, err := source.Open(name)
			if err != nil {
				return err
			}
			data, readErr := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
			closeErr := file.Close()
			if err := errors.Join(readErr, closeErr); err != nil {
				return err
			}
			total += len(data)
			if len(data) > maxFileBytes || total > MaxArchiveBytes || len(files) >= maxFiles-2 {
				return errors.New("skills package exceeds size or file-count limit")
			}
			if entry.Name() == "SKILL.md" && len(bytes.TrimSpace(data)) == 0 {
				return fmt.Errorf("empty skill file %s", name)
			}
			mode := fs.FileMode(0o644)
			if info.Mode().Perm()&0o111 != 0 {
				mode = 0o755
			}
			files["skills/"+name] = Entry{Data: data, Mode: mode}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	files["INSTALL.md"] = Entry{Mode: 0o644, Data: []byte("# Install this skills package\n\nUse an installed Splunk Observability Studio binary:\n\n    obstudio install PACKAGE.zip --target claude-code,cursor\n\nRun in the destination project, or supply --project PATH. No LLM is used.\nThe installer validates the rules and package hashes, and preserves user-edited files.\nThe package contains skills and rules; keep the existing agent connection to Studio configured.\n")}
	if err := validateFileParents(files); err != nil {
		return nil, err
	}
	manifest := Manifest{Format: Format, StudioVersion: version, Rules: "rules.yaml", Skills: names, Files: map[string]FileInfo{}}
	for name, entry := range files {
		manifest.Files[name] = FileInfo{SHA256: organizationrules.Digest(entry.Data), Mode: uint32(entry.Mode)}
	}
	return &Package{Manifest: manifest, Files: files}, nil
}

// Build writes the same validated content to a portable ZIP for distribution.
func Build(source fs.FS, rules []byte, version string) ([]byte, error) {
	pkg, err := FromSource(source, rules, version)
	if err != nil {
		return nil, err
	}
	files, manifest := pkg.Files, pkg.Manifest
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	files["manifest.json"] = Entry{Data: append(encoded, '\n'), Mode: 0o644}
	total := 0
	for _, entry := range files {
		total += len(entry.Data)
		if len(entry.Data) > maxFileBytes || total > MaxArchiveBytes {
			return nil, errors.New("final skills package exceeds expanded-size limit")
		}
	}
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	for _, name := range sortedKeys(files) {
		entry := files[name]
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(entry.Mode)
		out, err := w.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := out.Write(entry.Data); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	if buffer.Len() > MaxArchiveBytes {
		return nil, errors.New("compressed skills package exceeds size limit")
	}
	return buffer.Bytes(), nil
}

func Read(data []byte) (*Package, error) {
	if len(data) > MaxArchiveBytes {
		return nil, errors.New("skills package exceeds size limit")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open skills ZIP: %w", err)
	}
	if len(z.File) > maxFiles {
		return nil, errors.New("skills package exceeds file-count limit")
	}
	files := map[string]Entry{}
	seen := map[string]bool{}
	total := 0
	for _, file := range z.File {
		if err := validPath(file.Name); err != nil {
			return nil, err
		}
		key := strings.ToLower(file.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate or case-colliding archive path %s", file.Name)
		}
		seen[key] = true
		if !file.Mode().IsRegular() || file.UncompressedSize64 > maxFileBytes {
			return nil, fmt.Errorf("unsupported archive entry %s", file.Name)
		}
		reader, err := file.Open()
		if err != nil {
			return nil, err
		}
		contents, readErr := io.ReadAll(io.LimitReader(reader, maxFileBytes+1))
		closeErr := reader.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return nil, err
		}
		total += len(contents)
		if len(contents) > maxFileBytes || total > MaxArchiveBytes {
			return nil, errors.New("expanded skills package exceeds size limit")
		}
		files[file.Name] = Entry{Data: contents, Mode: file.Mode().Perm()}
	}
	if err := validateFileParents(files); err != nil {
		return nil, err
	}
	manifestFile, ok := files["manifest.json"]
	if !ok {
		return nil, errors.New("package is missing manifest.json")
	}
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(manifestFile.Data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("invalid package manifest: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("manifest must contain one JSON object")
	}
	if manifest.Format != Format || manifest.Rules != "rules.yaml" || len(manifest.Skills) == 0 || manifest.Files == nil {
		return nil, errors.New("unsupported or incomplete skills manifest")
	}
	if len(manifest.Files) != len(files)-1 {
		return nil, errors.New("package file inventory mismatch")
	}
	names := map[string]bool{}
	for _, name := range manifest.Skills {
		if !skillName(name) || names[name] {
			return nil, fmt.Errorf("invalid or duplicate skill name %q", name)
		}
		names[name] = true
		entry, ok := files["skills/"+name+"/SKILL.md"]
		if !ok || len(bytes.TrimSpace(entry.Data)) == 0 {
			return nil, fmt.Errorf("missing SKILL.md for %s", name)
		}
	}
	for name, info := range manifest.Files {
		entry, ok := files[name]
		if !ok || organizationrules.Digest(entry.Data) != info.SHA256 || uint32(entry.Mode) != info.Mode || info.Mode != 0o644 && info.Mode != 0o755 {
			return nil, fmt.Errorf("package hash or mode mismatch for %s", name)
		}
		if name == "rules.yaml" || name == "INSTALL.md" {
			continue
		}
		parts := strings.Split(name, "/")
		if len(parts) < 3 || parts[0] != "skills" || parts[1] != "references" && !names[parts[1]] {
			return nil, fmt.Errorf("unlisted package content %s", name)
		}
	}
	if _, err := organizationrules.Validate(files["rules.yaml"].Data); err != nil {
		return nil, fmt.Errorf("package rules: %w", err)
	}
	delete(files, "manifest.json")
	return &Package{Manifest: manifest, Files: files}, nil
}

func validPath(name string) error {
	if !fs.ValidPath(name) || name == "." || path.Clean(name) != name {
		return fmt.Errorf("unsafe package path %q", name)
	}
	for _, component := range strings.Split(name, "/") {
		// A portable archive uses printable ASCII paths and avoids Windows aliases.
		for _, r := range component {
			if r < 32 || r > 126 || strings.ContainsRune(`<>:"\|?*`, r) {
				return fmt.Errorf("non-portable package path %q", name)
			}
		}
		if strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") {
			return fmt.Errorf("non-portable package path %q", name)
		}
		base := strings.ToUpper(strings.Split(component, ".")[0])
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9' {
			return fmt.Errorf("reserved package path %q", name)
		}
	}
	return nil
}

func skillName(name string) bool {
	if len(name) < 1 || len(name) > 64 || name == "references" || name[0] == '-' {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for name := range values {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}

func validateFileParents(files map[string]Entry) error {
	paths := make(map[string]string, len(files))
	for name := range files {
		paths[strings.ToLower(name)] = name
	}
	for name := range files {
		for parent := path.Dir(strings.ToLower(name)); parent != "."; parent = path.Dir(parent) {
			if file, exists := paths[parent]; exists {
				return fmt.Errorf("package path %s is both a file and a directory for %s", file, name)
			}
		}
	}
	return nil
}
