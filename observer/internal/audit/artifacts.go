package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// SkillArtifact names one machine-readable file a skill writes into the same
// .observe directory as the audit.
type SkillArtifact struct {
	Name  string
	Skill string
}

// SkillArtifacts lists, in workflow order, the files the Explorer's artifacts
// view shows. The view only ever reads these fixed names, never one taken from
// the request.
var SkillArtifacts = []SkillArtifact{
	{Name: "otel-audit.json", Skill: "otel-audit"},
	{Name: "otel-instrumentation.json", Skill: "otel-instrument"},
	{Name: "otel-verify.json", Skill: "otel-verify"},
	{Name: "dashboards.preview.json", Skill: "splunk-dashboard"},
}

// maxArtifactViewBytes caps each file returned inline. The view renders the
// whole file, so a larger one is described rather than sent.
const maxArtifactViewBytes = 1 << 20 // 1 MiB

// ArtifactStatus describes what the view can show for one artifact.
type ArtifactStatus string

const (
	ArtifactOK       ArtifactStatus = "ok"
	ArtifactMissing  ArtifactStatus = "missing"
	ArtifactInvalid  ArtifactStatus = "invalid"
	ArtifactTooLarge ArtifactStatus = "too_large"
	ArtifactError    ArtifactStatus = "error"
)

// ArtifactFile is one skill artifact as the view receives it. Only the
// basename is exposed, never the absolute path.
type ArtifactFile struct {
	Name   string         `json:"name"`
	Skill  string         `json:"skill"`
	Status ArtifactStatus `json:"status"`
	// ModifiedAt is the file's modification time (RFC 3339, UTC).
	ModifiedAt string `json:"modifiedAt,omitempty"`
	Size       int64  `json:"size,omitempty"`
	// Content is the file's JSON, present only when Status is ok.
	Content json.RawMessage `json:"content,omitempty"`
	Message string          `json:"message,omitempty"`
}

// ReadSkillArtifacts reads every SkillArtifact from the audit's .observe
// directory through the same root-scoped reader as the audit, so a symlink
// that leaves the workspace reads as missing.
func (r *Resolver) ReadSkillArtifacts() []ArtifactFile {
	dir := filepath.Dir(r.reportPath)
	files := make([]ArtifactFile, 0, len(SkillArtifacts))
	for _, artifact := range SkillArtifacts {
		files = append(files, r.readSkillArtifact(filepath.Join(dir, artifact.Name), artifact))
	}

	return files
}

func (r *Resolver) readSkillArtifact(path string, artifact SkillArtifact) ArtifactFile {
	file := ArtifactFile{Name: artifact.Name, Skill: artifact.Skill}

	// Stat first so an oversized file is described without being read.
	info, err := r.statContained(path)
	if err != nil {
		file.Status = ArtifactMissing
		file.Message = fmt.Sprintf("No %s yet. Run $%s to generate it.", artifact.Name, artifact.Skill)

		return file
	}
	file.ModifiedAt = info.ModTime().UTC().Format(time.RFC3339)
	file.Size = info.Size()
	if info.Size() > maxArtifactViewBytes {
		file.Status = ArtifactTooLarge
		file.Message = fmt.Sprintf("%s is too large to show here (%d bytes, limit %d).", artifact.Name, info.Size(), maxArtifactViewBytes)

		return file
	}

	raw, info, err := r.readContainedInfo(path)
	switch {
	case errors.Is(err, ErrNoReport):
		file = ArtifactFile{Name: artifact.Name, Skill: artifact.Skill, Status: ArtifactMissing}
		file.Message = fmt.Sprintf("No %s yet. Run $%s to generate it.", artifact.Name, artifact.Skill)

		return file
	case err != nil:
		file.Status = ArtifactError
		file.Message = err.Error()

		return file
	}
	// Describe the bytes actually read, in case the file changed after the stat.
	file.ModifiedAt = info.ModTime().UTC().Format(time.RFC3339)
	file.Size = int64(len(raw))
	if len(raw) > maxArtifactViewBytes {
		file.Status = ArtifactTooLarge
		file.Message = fmt.Sprintf("%s is too large to show here (limit %d bytes).", artifact.Name, maxArtifactViewBytes)

		return file
	}
	if !json.Valid(raw) {
		file.Status = ArtifactInvalid
		file.Message = fmt.Sprintf("%s is not valid JSON. Re-run $%s to regenerate it.", artifact.Name, artifact.Skill)

		return file
	}
	file.Status = ArtifactOK
	file.Content = raw

	return file
}
