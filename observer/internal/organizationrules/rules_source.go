package organizationrules

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type RulesSource struct {
	mediaType         string
	downloadPath      string
	Provider          string    `json:"provider,omitempty"`
	DocumentHash      string    `json:"documentHash,omitempty"`
	DocumentVersion   int       `json:"documentVersion,omitempty"`
	ConversionVersion int       `json:"conversionVersion,omitempty"`
	Mode              string    `json:"mode"`
	URL               string    `json:"url,omitempty"`
	ETag              string    `json:"etag,omitempty"`
	LastModified      string    `json:"lastModified,omitempty"`
	Repository        string    `json:"repository,omitempty"`
	Branch            string    `json:"branch,omitempty"`
	Path              string    `json:"path"`
	RulesCommit       string    `json:"rulesCommit,omitempty"`
	FetchedAt         time.Time `json:"fetchedAt"`
}

type conversionCommitKey struct{}

// WithConversionCommit observes a draft stored by the current request.
func WithConversionCommit(ctx context.Context, committed func()) context.Context {
	return context.WithValue(ctx, conversionCommitKey{}, committed)
}

// SetConversionContext reports completion after the Studio draft is updated.
func (w *Workspace) SetConversionContext(ctx context.Context, result Conversion) {
	w.SetConversion(result)
	if committed, ok := ctx.Value(conversionCommitKey{}).(func()); ok && committed != nil {
		committed()
	}
}

const SourceConfigPath = ".obstudio/rules-source.json"

const sourceTimeout = 45 * time.Second

type SourceConfig struct {
	Provider   string `json:"provider,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Mode       string `json:"mode"`
	Connection string `json:"connection,omitempty"`
	URL        string `json:"url,omitempty"`
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Path       string `json:"path,omitempty"`
}

type sourceManifest struct {
	Hash   string       `json:"hash"`
	Config SourceConfig `json:"config"`
	Source RulesSource  `json:"rulesSource"`
}

func (w *Workspace) SourceConfig() (SourceConfig, error) {
	data, err := w.sourceRead(SourceConfigPath, 16<<10)
	if errors.Is(err, os.ErrNotExist) {
		return SourceConfig{Mode: "local"}, nil
	}
	if err != nil {
		return SourceConfig{}, err
	}
	var cfg SourceConfig
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&cfg); err != nil {
		return cfg, errors.New("cannot read rules source settings")
	}
	if dec.Decode(new(any)) != io.EOF {
		return cfg, errors.New("rules source settings must contain one JSON object")
	}
	return cfg, ValidateSourceConfig(cfg)
}

func ValidateSourceConfig(c SourceConfig) error {
	if c.Mode == "local" {
		if c.Provider != "" || c.Agent != "" || c.Model != "" || c.Effort != "" || c.Connection != "" || c.URL != "" || c.Repository != "" || c.Branch != "" || c.Path != "" {
			return errors.New("local mode accepts no repository settings")
		}
		return nil
	}
	if c.Mode != "remote" {
		return errors.New("rules mode must be local or remote")
	}
	if c.Provider != "" && c.Provider != "github" && c.Provider != "gitlab" && c.Provider != "confluence" && c.Provider != "url" {
		return errors.New("choose GitHub, GitLab, Confluence, or URL")
	}
	if c.Provider == "url" && (c.URL == "" || c.Connection != "") {
		return errors.New("a plain URL source needs a rules file URL and uses no saved connection")
	}
	if c.Agent != "" && c.Agent != "codex" && c.Agent != "claude-code" {
		return errors.New("choose Codex or Claude Code to convert the document")
	}
	if (c.Model != "" || c.Effort != "") && c.Agent == "" {
		return errors.New("choose a coding agent for the conversion model")
	}
	if err := validateConversionModel(c.Model); err != nil {
		return err
	}
	if err := validateConversionEffort(c.Effort); err != nil {
		return err
	}
	if c.Provider == "confluence" {
		if c.Repository != "" || c.Branch != "" || c.Path != "" {
			return errors.New("Confluence uses a page URL")
		}
		if c.Connection != "" && !connectionIDPattern.MatchString(c.Connection) {
			return errors.New("invalid Confluence connection ID")
		}
		_, _, err := confluencePage(c.URL)
		return err
	}
	if c.URL != "" {
		if c.Connection != "" && !connectionIDPattern.MatchString(c.Connection) {
			return errors.New("invalid rules connection ID")
		}
		if c.Repository != "" || c.Branch != "" || c.Path != "" {
			return errors.New("choose a rules file URL or repository settings")
		}
		location, err := rulesDownloadURL(c.URL)
		if err != nil {
			return err
		}
		return validateRulesDownloadURL(location)
	}
	if c.Connection != "" {
		return errors.New("repository connections require a rules file URL")
	}
	if c.Repository == "" || c.Branch == "" || !fs.ValidPath(c.Path) || strings.ContainsAny(c.Path, "\\\x00") {
		return errors.New("remote mode needs a repository, branch, and relative rules file path")
	}
	if strings.HasPrefix(c.Branch, "-") || strings.ContainsAny(c.Branch, "\x00\n\r") {
		return errors.New("invalid rules branch")
	}
	// Git also accepts executable remote helpers. Limit configuration to file and standard network transports.
	if filepath.IsAbs(c.Repository) {
		return nil
	}
	if regexp.MustCompile(`^[A-Za-z0-9_.-]+@[A-Za-z0-9_.-]+:[^\s]+$`).MatchString(c.Repository) {
		return nil
	}
	u, err := url.Parse(c.Repository)
	if err != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("use a credential-free Git repository address")
	}
	switch u.Scheme {
	case "https", "http", "ssh", "file":
	default:
		return errors.New("use an HTTPS, SSH, or local Git repository")
	}
	if u.User != nil {
		if _, password := u.User.Password(); password || u.Scheme != "ssh" {
			return errors.New("keep repository credentials in Git authentication, outside source settings")
		}
	}
	if u.Scheme != "file" && u.Host == "" {
		return errors.New("repository address needs a host")
	}
	return nil
}

func (w *Workspace) SetSource(c SourceConfig) error {
	return w.UpdateSource(c, w.sourceWrite)
}

// UpdateSource holds the source lock while a caller saves settings together
// with related files in its existing rollback batch.
func (w *Workspace) UpdateSource(c SourceConfig, write func(string, []byte) error) error {
	if err := ValidateSourceConfig(c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), sourceTimeout)
	defer cancel()
	unlock, err := w.lockSourceState(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	data, _ := json.MarshalIndent(c, "", "  ")
	return write(SourceConfigPath, append(data, '\n'))
}

func (w *Workspace) setSourceLocked(c SourceConfig) error {
	data, _ := json.MarshalIndent(c, "", "  ")
	return w.sourceWrite(SourceConfigPath, append(data, '\n'))
}

// Serialize only settings/cache publication, leaving retrieval and conversion interruptible.
func (w *Workspace) lockSourceState(ctx context.Context) (func(), error) {
	if w.rootErr != nil {
		return nil, w.rootErr
	}
	root, err := os.OpenRoot(w.Root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(".obstudio", 0700); err != nil {
		return nil, err
	}
	lock, err := root.OpenFile(".obstudio/rules-source.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = lock.Close()
			return nil, err
		}
		if sourceLock(lock) == nil {
			return func() { _ = lock.Close() }, nil
		}
		select {
		case <-ctx.Done():
			_ = lock.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

var ErrSourceChanged = errors.New("rules source changed during retrieval; reload source settings")

func (w *Workspace) SelectSource(ctx context.Context, cfg SourceConfig, baseURL string) (Document, error) {
	if err := ValidateSourceConfig(cfg); err != nil {
		return Document{}, err
	}
	previous, err := w.sourceRead(SourceConfigPath, 16<<10)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Document{}, err
	}
	candidate := &Workspace{Root: w.Root, rootErr: w.rootErr, RepositoryConnections: w.RepositoryConnections, DocumentConnections: w.DocumentConnections, RemoteDocumentConverter: w.RemoteDocumentConverter, staging: true}
	var doc Document
	var loadErr error
	var storedConversion *Conversion
	if cfg.Mode == "local" {
		doc, loadErr = w.Read()
		if loadErr == nil && doc.Exists {
			doc.RulesSource = &RulesSource{Mode: "local", Path: doc.Path, FetchedAt: time.Now().UTC()}
		}
	} else {
		doc, loadErr = candidate.resolveRemote(ctx, cfg)
	}
	if converted := candidate.Conversion(); converted != nil && ctx.Err() == nil {
		w.SetConversionContext(ctx, *converted)
		storedConversion = converted
	}
	selectedOrigin := doc.RulesSource
	if loadErr == nil && doc.Exists {
		if err := ctx.Err(); err != nil {
			loadErr = err
		} else {
			doc, loadErr = w.snapshotDocument(doc, doc.RulesSource)
		}
	}
	if loadErr == nil {
		loadErr = ctx.Err()
	}
	if loadErr == nil {
		unlock, lockErr := w.lockSourceState(ctx)
		if lockErr != nil {
			if storedConversion == nil {
				return Document{}, lockErr
			}
			loadErr = lockErr
		} else {
			defer unlock()
			current, readErr := w.sourceRead(SourceConfigPath, 16<<10)
			if (readErr != nil && !errors.Is(readErr, os.ErrNotExist)) || !bytes.Equal(previous, current) {
				return Document{}, ErrSourceChanged
			}
			if err := w.setSourceLocked(cfg); err != nil {
				return Document{}, err
			}
			if cfg.Mode == "remote" && doc.Exists {
				doc.RulesSource = selectedOrigin
				_, loadErr = w.activateSourceLocked(cfg, doc, *selectedOrigin)
				if loadErr != nil {
					if err := w.restoreSourceSettings(previous); err != nil {
						return Document{}, err
					}
				}
			}
		}
	}
	if loadErr != nil {
		conversion := doc.Conversion
		if storedConversion != nil {
			conversion = storedConversion
		}
		doc, err = w.ReadStatus()
		if err != nil {
			doc = Document{Diagnostics: []Diagnostic{}}
		}
		doc.SourceError, doc.Conversion = loadErr.Error(), conversion
	} else {
		doc.SourceConfig = &cfg
	}
	status := w.SetupStatus(baseURL)
	if loadErr != nil {
		status.Status, status.Message = failureCode(loadErr), loadErr.Error()
	} else if doc.Exists {
		status.Status, status.Message = "ready", ""
	}
	status.setUI(baseURL)
	doc.Setup = &status
	return doc, nil
}

func (w *Workspace) restoreSourceSettings(previous []byte) error {
	if previous != nil {
		return w.sourceWrite(SourceConfigPath, previous)
	}
	root, err := os.OpenRoot(w.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(SourceConfigPath)
}

func (w *Workspace) ReadStatus() (Document, error) {
	cfg, err := w.SourceConfig()
	if err != nil {
		return Document{}, &setupError{code: "invalid_source", err: err}
	}
	if cfg.Mode == "local" {
		d, e := w.Read()
		d.SourceConfig = &cfg
		return d, e
	}
	local, _ := w.Read()
	d := Document{SourceConfig: &cfg, LocalHash: &local.Hash, SourceError: w.lastSourceError(cfg), Diagnostics: []Diagnostic{}}
	data, err := w.sourceRead(".obstudio/rules-cache/active.json", 32<<10)
	if errors.Is(err, os.ErrNotExist) {
		if d.SourceError == "" {
			d.SourceError = "Remote rules have not been loaded. They will be fetched when a run starts."
		}
		return d, nil
	}
	if err != nil {
		return d, err
	}
	var m sourceManifest
	if err = json.Unmarshal(data, &m); err != nil {
		return d, errors.New("cannot read cached rules metadata")
	}
	if m.Config != cfg {
		return d, nil
	}
	if len(m.Hash) != 64 || strings.Trim(m.Hash, "0123456789abcdef") != "" {
		return d, errors.New("invalid cached rules hash")
	}
	raw, err := w.sourceRead(".obstudio/rules-cache/blobs/"+m.Hash+".yaml", MaxBytes)
	if err != nil {
		return d, err
	}
	if Digest(raw) != m.Hash {
		return d, errors.New("cached rules content differs from its hash")
	}
	d = Inspect(raw)
	d.SourceConfig = &cfg
	d.LocalHash = &local.Hash
	d.RulesSource = &m.Source
	d.Path = filepath.Join(w.Root, ".obstudio/rules-cache/blobs", m.Hash+".yaml")
	d.SourceError = w.lastSourceError(cfg)
	return d, nil
}

func (w *Workspace) Resolve(ctx context.Context) (Document, error) {
	cfg, err := w.SourceConfig()
	if err != nil {
		return Document{}, &setupError{code: "invalid_source", err: err}
	}
	var d Document
	if cfg.Mode == "local" {
		d, err = w.Read()
		if err == nil && d.Exists {
			d.RulesSource = &RulesSource{Mode: "local", Path: d.Path, FetchedAt: time.Now().UTC()}
		}
	} else {
		d, err = w.resolveRemote(ctx, cfg)
	}
	if err != nil {
		if cfg.Mode == "remote" {
			status, _ := json.Marshal(map[string]any{"config": cfg, "error": err.Error(), "code": failureCode(err)})
			_ = w.sourceWrite(".obstudio/rules-cache/error.json", status)
		}
		return d, err
	}
	d.SourceConfig = &cfg
	if !d.Exists {
		return d, nil
	}
	if len(d.Diagnostics) > 0 {
		return d, setupFailure("invalid_rules", "organization rules are invalid; correct the reported fields")
	}
	snap, err := w.snapshotDocument(d, d.RulesSource)
	snap.SourceConfig = &cfg
	return snap, err
}

func (w *Workspace) Snapshot(raw []byte, source *RulesSource) (Document, error) {
	return w.snapshotDocument(Inspect(raw), source)
}

func (w *Workspace) snapshotDocument(d Document, source *RulesSource) (Document, error) {
	if len(d.Diagnostics) > 0 {
		return d, setupFailure("invalid_rules", "organization rules are invalid")
	}
	raw := []byte(d.YAML)
	d.RulesSource = source
	root, err := os.OpenRoot(w.Root)
	if err != nil {
		return d, err
	}
	defer root.Close()
	const snapshots = ".obstudio/rules-runs"
	if err = root.MkdirAll(snapshots, 0700); err != nil {
		return d, err
	}
	sourceID := snapshotSourceID(source)
	dir := snapshots + "/run-" + Digest([]byte(d.Hash+sourceID))
	reuse := func() (Document, error) {
		saved, err := readSourceFile(root, dir+"/rules.yaml", MaxBytes)
		if err != nil {
			return d, err
		}
		metadata, err := readSourceFile(root, dir+"/rules.yaml.source.json", len(sourceID)+64)
		if err != nil {
			return d, err
		}
		var stored *RulesSource
		if !bytes.Equal(saved, raw) || json.Unmarshal(metadata, &stored) != nil || snapshotSourceID(stored) != sourceID {
			return d, errors.New("saved rules copy differs from the selected rules or source")
		}
		d.Path = w.RootPath(dir + "/rules.yaml")
		d.RulesSource = stored
		return d, nil
	}
	if _, err = root.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return d, err
		}
		return reuse()
	}

	metadata, err := json.Marshal(source)
	if err != nil {
		return d, err
	}
	staging := snapshots + "/.pending-" + rand.Text()
	if err = root.Mkdir(staging, 0700); err != nil {
		return d, err
	}
	defer root.RemoveAll(staging)
	if err = root.WriteFile(staging+"/rules.yaml", raw, 0600); err != nil {
		return d, err
	}
	if err = root.WriteFile(staging+"/rules.yaml.source.json", metadata, 0600); err != nil {
		return d, err
	}
	if err = root.Rename(staging, dir); err != nil {
		if _, statErr := root.Lstat(dir); statErr == nil {
			// Another resolver can publish the same complete snapshot first.
			return reuse()
		}
		return d, err
	}
	d.Path = w.RootPath(dir + "/rules.yaml")
	return d, nil
}

func snapshotSourceID(source *RulesSource) string {
	if source == nil {
		return "null"
	}
	stable := *source
	stable.FetchedAt = time.Time{}
	data, _ := json.Marshal(stable)
	return string(data)
}

func (w *Workspace) RootPath(name string) string {
	return filepath.Join(w.Root, filepath.FromSlash(name))
}

func (w *Workspace) resolveRemote(parent context.Context, cfg SourceConfig) (Document, error) {
	ctx, cancel := context.WithCancel(parent)
	if cfg.Agent == "" {
		cancel()
		ctx, cancel = context.WithTimeout(parent, sourceTimeout)
	}
	defer cancel()
	root, err := os.OpenRoot(w.Root)
	if err != nil {
		return Document{}, err
	}
	defer root.Close()
	const cache = ".obstudio/rules-cache"
	if err := root.MkdirAll(cache, 0700); err != nil {
		return Document{}, err
	}
	lock, err := root.OpenFile(cache+"/fetch.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return Document{}, err
	}
	defer lock.Close()
	for {
		if sourceLock(lock) == nil {
			break
		}
		select {
		case <-ctx.Done():
			return Document{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	if cfg.Provider == "confluence" {
		return w.resolveConfluence(ctx, cfg)
	}
	if cfg.URL != "" {
		return w.resolveRemoteURL(ctx, cfg)
	}
	cfgBytes, _ := json.Marshal(cfg)
	gitPath := cache + "/git-" + Digest(cfgBytes)
	if err = root.MkdirAll(gitPath, 0700); err != nil {
		return Document{}, err
	}
	gitDir := w.RootPath(gitPath)
	git := func(limit int, args ...string) ([]byte, error) {
		commandContext, stop := context.WithTimeout(ctx, sourceTimeout)
		defer stop()
		cmd := exec.CommandContext(commandContext, "git", append([]string{"-c", "protocol.ext.allow=never", "--git-dir", gitDir}, args...)...)
		cmd.WaitDelay = time.Second
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
		if os.Getenv("GIT_SSH_COMMAND") == "" {
			cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -oBatchMode=yes")
		}
		var output boundedOutput
		output.limit = limit
		cmd.Stdout = &output
		cmd.Stderr = io.Discard
		if e := cmd.Run(); e != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("Git rules retrieval failed; check repository access, branch, and file path")
		}
		return output.Bytes(), nil
	}
	if _, err = git(4096, "init", "--bare", "--quiet"); err != nil {
		return Document{}, err
	}
	if _, err = git(4096, "check-ref-format", "refs/heads/"+cfg.Branch); err != nil {
		return Document{}, errors.New("invalid rules branch")
	}
	if _, err = git(4096, "fetch", "--quiet", "--no-tags", "--depth=1", cfg.Repository, "refs/heads/"+cfg.Branch); err != nil {
		return Document{}, err
	}
	rev, err := git(256, "rev-parse", "FETCH_HEAD^{commit}")
	if err != nil {
		return Document{}, err
	}
	commit := strings.TrimSpace(string(rev))
	tree, err := git(4096, "ls-tree", commit, "--", cfg.Path)
	if err != nil {
		return Document{}, err
	}
	fields := strings.Fields(string(tree))
	if len(fields) < 4 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
		return Document{}, errors.New("remote rules path must name a regular file")
	}
	raw, err := git(MaxBytes, "show", commit+":"+cfg.Path)
	if err != nil {
		return Document{}, err
	}
	source := RulesSource{Mode: "remote", Repository: cfg.Repository, Branch: cfg.Branch, Path: cfg.Path, RulesCommit: commit, FetchedAt: time.Now().UTC()}
	return w.resolveRemoteFile(ctx, cfg, raw, source)
}

func (w *Workspace) activateSource(ctx context.Context, cfg SourceConfig, raw []byte, source RulesSource) (Document, error) {
	return w.activateInspectedSource(ctx, cfg, Inspect(raw), source)
}

func (w *Workspace) activateInspectedSource(ctx context.Context, cfg SourceConfig, d Document, source RulesSource) (Document, error) {
	if !w.staging {
		unlock, err := w.lockSourceState(ctx)
		if err != nil {
			return Document{}, err
		}
		defer unlock()
	}
	return w.activateSourceLocked(cfg, d, source)
}

func (w *Workspace) activateSourceLocked(cfg SourceConfig, d Document, source RulesSource) (Document, error) {
	if len(d.Diagnostics) > 0 {
		return d, setupFailure("invalid_rules", "Remote rules could not be loaded. "+d.Diagnostics[0].Message)
	}
	if w.staging {
		d.RulesSource = &source
		return d, nil
	}
	current, err := w.SourceConfig()
	if err != nil || current != cfg {
		return Document{}, setupFailure("source_changed", "rules source changed during retrieval; start again")
	}
	if err = w.sourceWrite(".obstudio/rules-cache/blobs/"+d.Hash+".yaml", []byte(d.YAML)); err != nil {
		return d, err
	}
	manifest, _ := json.Marshal(sourceManifest{Hash: d.Hash, Config: cfg, Source: source})
	if err = w.sourceWrite(".obstudio/rules-cache/active.json", manifest); err != nil {
		return d, err
	}
	_ = w.sourceWrite(".obstudio/rules-cache/error.json", []byte("{}"))
	d.RulesSource = &source
	return d, nil
}

func (w *Workspace) sourceRead(name string, limit int) ([]byte, error) {
	root, err := os.OpenRoot(w.Root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readSourceFile(root, name, limit)
}

func readSourceFile(root *os.Root, name string, limit int) ([]byte, error) {
	f, err := openReadOnlyFile(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("rules source needs a regular file: %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(data) > limit {
		return nil, errors.New("rules source file is too large")
	}
	return data, err
}

func (w *Workspace) sourceWrite(name string, data []byte) error {
	if w.rootErr != nil {
		return w.rootErr
	}
	root, err := os.OpenRoot(w.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Dir(name)
	if err = root.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// A unique name plus rename publishes complete bytes to readers.
	temporary := filepath.Join(dir, ".source-"+rand.Text())
	tmp, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(temporary, name)
}

func (w *Workspace) lastSourceError(cfg SourceConfig) string {
	raw, err := w.sourceRead(".obstudio/rules-cache/error.json", 32<<10)
	if err != nil {
		return ""
	}
	var last struct {
		Config SourceConfig `json:"config"`
		Error  string       `json:"error"`
	}
	if json.Unmarshal(raw, &last) == nil && last.Config == cfg {
		return last.Error
	}
	return ""
}
