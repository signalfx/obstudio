package organizationrules

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

// Workspace fixes the rules location once at Studio startup. Callers cannot
// select another application's policy through a request parameter.
type Workspace struct {
	RepositoryConnections   *ConnectionStore
	DocumentConnections     *DocumentConnectionStore
	RemoteDocumentConverter func(context.Context, string, SourceDocument) (Conversion, error)
	Root                    string
	rootErr                 error
	instanceID              string
	mu                      sync.Mutex
	staging                 bool
	conversion              *Conversion
}

func (w *Workspace) SetConversion(result Conversion) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.conversion = &result
}
func (w *Workspace) Conversion() *Conversion {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.conversion == nil {
		return nil
	}
	result := *w.conversion
	return &result
}

type Document struct {
	Conversion   *Conversion   `json:"conversion,omitempty"`
	Setup        *Setup        `json:"setup,omitempty"`
	LocalHash    *string       `json:"localHash,omitempty"`
	SourceConfig *SourceConfig `json:"sourceConfig,omitempty"`
	RulesSource  *RulesSource  `json:"rulesSource,omitempty"`
	SourceError  string        `json:"sourceError,omitempty"`
	YAML         string        `json:"yaml"`
	Path         string        `json:"path,omitempty"`
	Hash         string        `json:"hash"`
	File         *File         `json:"file,omitempty"`
	Diagnostics  []Diagnostic  `json:"diagnostics"`
	Exists       bool          `json:"exists"`
}

type Diagnostic struct {
	Rule    string `json:"rule,omitempty"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

func NewWorkspace(root string) *Workspace {
	absolute, err := filepath.Abs(root)
	return &Workspace{Root: absolute, rootErr: err, instanceID: rand.Text()}
}

func (w *Workspace) Directory() (string, error) {
	return w.Root, w.rootErr
}

func (w *Workspace) Read() (Document, error) {
	directory, err := w.Directory()
	if err != nil {
		return Document{}, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Document{}, err
	}
	defer root.Close()
	name := filepath.FromSlash(ProjectPath)
	info, err := root.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return Document{Diagnostics: []Diagnostic{}}, nil
	}
	if err != nil {
		return Document{}, err
	}
	if !info.Mode().IsRegular() {
		return Document{}, errors.New("Studio rules must be a regular file")
	}
	f, err := openReadOnlyFile(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return Document{Diagnostics: []Diagnostic{}}, nil
	}
	if err != nil {
		return Document{}, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return Document{}, err
	}
	if !info.Mode().IsRegular() {
		return Document{}, errors.New("Studio rules must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return Document{}, err
	}
	document := Inspect(data)
	document.Path = filepath.Join(w.Root, filepath.FromSlash(ProjectPath))
	return document, nil
}

func Schema() json.RawMessage { return append(json.RawMessage(nil), schemaBytes...) }

func Inspect(data []byte) Document {
	file, err := Validate(data)
	return rulesDocument(data, file, err, nil)
}

func inspectDecodedRules(data []byte, parsed *yaml.Node, err error) Document {
	var file *File
	if err == nil {
		file, err = validateRulesDocument(data, parsed)
	}
	return rulesDocument(data, file, err, parsed)
}

func rulesDocument(data []byte, file *File, err error, parsed *yaml.Node) Document {
	d := Document{YAML: string(data), Hash: Digest(data), Exists: true, Diagnostics: []Diagnostic{}}
	if err == nil {
		d.File = file
		return d
	}
	var schemaErr *jsonschema.ValidationError
	if !errors.As(err, &schemaErr) {
		d.Diagnostics = append(d.Diagnostics, Diagnostic{Field: "yaml", Message: err.Error()})
		return d
	}
	var raw struct {
		Rules []struct {
			ID string `yaml:"id"`
		} `yaml:"rules"`
	}
	if parsed != nil {
		_ = parsed.Decode(&raw)
	} else {
		_ = yaml.Unmarshal(data, &raw)
	}
	var collect func(*jsonschema.ValidationError)
	collect = func(e *jsonschema.ValidationError) {
		if len(e.Causes) > 0 {
			for _, cause := range e.Causes {
				collect(cause)
			}
			return
		}
		parts := e.InstanceLocation
		diag := Diagnostic{Field: strings.Join(parts, "."), Message: e.Error()}
		if len(parts) > 1 && parts[0] == "rules" {
			if index, parseErr := strconv.Atoi(parts[1]); parseErr == nil && index >= 0 && index < len(raw.Rules) {
				diag.Rule = raw.Rules[index].ID
			}
			if len(parts) > 2 {
				diag.Field = strings.Join(parts[2:], ".")
			}
		}
		d.Diagnostics = append(d.Diagnostics, diag)
	}
	collect(schemaErr)
	return d
}
