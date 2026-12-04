package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Setup contains no credentials and never downloads rules or creates a run.
type Setup struct {
	Status                string        `json:"status"`
	Message               string        `json:"message,omitempty"`
	StudioID              string        `json:"studioId"`
	StudioFolder          string        `json:"studioFolder"`
	UIPath                string        `json:"uiPath,omitempty"`
	UIURL                 string        `json:"uiUrl,omitempty"`
	Source                *SourceConfig `json:"source,omitempty"`
	CredentialEnvironment string        `json:"credentialEnvironment,omitempty"`
	LastFailure           *SetupFailure `json:"lastFailure,omitempty"`
}

type SetupFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type LoadRequest struct {
	Required         bool   `json:"required,omitempty"`
	ExpectedStudioID string `json:"expectedStudioId,omitempty"`
}

type setupError struct {
	code string
	err  error
}

func (e *setupError) Error() string { return e.err.Error() }
func (e *setupError) Unwrap() error { return e.err }
func setupFailure(code, message string) error {
	return &setupError{code: code, err: errors.New(message)}
}

func failureCode(err error) string {
	var setup *setupError
	if errors.As(err, &setup) {
		return setup.code
	}
	var status *rulesHTTPError
	var documentStatus *confluenceHTTPError
	code := 0
	if errors.As(err, &status) {
		if status.Code != "" {
			return status.Code
		}
		code = status.Status
	}
	if errors.As(err, &documentStatus) {
		code = documentStatus.Status
	}
	if code != 0 {
		switch code {
		case 401, 403:
			return "access_denied"
		case 404:
			return "not_found_or_denied"
		}
	}
	return "unavailable"
}

func (w *Workspace) SetupStatus(baseURL string) Setup {
	identityRoot := w.Root
	if canonical, err := filepath.EvalSymlinks(w.Root); err == nil {
		identityRoot = canonical
	}
	s := Setup{Status: "configured", StudioID: Digest([]byte(identityRoot)), StudioFolder: w.Root}
	if baseURL != "" {
		s.StudioID = Digest([]byte(identityRoot + "\x00" + w.instanceID))
	}
	cfg, err := w.SourceConfig()
	if err != nil {
		s.Status, s.Message = "invalid_source", err.Error()
	} else {
		s.Source = &cfg
		if cfg.Mode == "local" {
			doc, err := w.Read()
			switch {
			case err != nil:
				s.Status, s.Message = "unavailable", "Local rules could not be read."
			case !doc.Exists:
				s.Status, s.Message = "not_configured", "Choose a rules file or repository link."
			case len(doc.Diagnostics) > 0:
				s.Status, s.Message = "invalid_rules", "Correct the rules file before continuing."
			}
		} else {
			var failed struct {
				Config SourceConfig `json:"config"`
				Code   string       `json:"code"`
				Error  string       `json:"error"`
			}
			if data, err := w.sourceRead(".obstudio/rules-cache/error.json", 32<<10); err == nil && json.Unmarshal(data, &failed) == nil && failed.Config == cfg && failed.Error != "" {
				if failed.Code == "" {
					failed.Code = "unavailable"
				}
				s.LastFailure = &SetupFailure{Code: failed.Code, Message: failed.Error}
			}
			if cfg.Provider == "confluence" {
				if cfg.Connection != "" {
					store, err := w.Documents()
					if err != nil {
						s.Status, s.Message = "needs_connection", err.Error()
					} else if _, err := store.Get(cfg.Connection); err != nil {
						s.Status, s.Message = "needs_connection", err.Error()
					}
				}
			} else if cfg.Connection != "" {
				store, err := w.Connections()
				if err != nil {
					s.Status, s.Message = "needs_connection", err.Error()
				} else if c, err := store.Get(cfg.Connection); err != nil {
					s.Status, s.Message = "needs_connection", err.Error()
				} else {
					s.CredentialEnvironment = c.TokenEnv
					if c.TokenEnv != "" && os.Getenv(c.TokenEnv) == "" {
						s.Status, s.Message = "needs_credential", "Set the connection's token environment variable."
					}
				}
			} else if cfg.Provider != "url" {
				if c, err := environmentRulesConnection(); err != nil {
					s.Status, s.Message = "invalid_source", err.Error()
				} else if c != nil && rulesLinkMatchesConnection(cfg.URL, *c) {
					s.CredentialEnvironment = "OBSTUDIO_RULES_TOKEN"
					if os.Getenv(s.CredentialEnvironment) == "" {
						s.Status, s.Message = "needs_credential", "Set OBSTUDIO_RULES_TOKEN in Studio's environment."
					}
				}
			}
		}
	}
	s.setUI(baseURL)
	return s
}

func (s *Setup) CheckStudio(expected string) error {
	if expected != "" && expected != s.StudioID {
		s.Status, s.Message = "studio_mismatch", "This connection points to a different Studio. Select the intended Studio before retrying."
		return setupFailure(s.Status, s.Message)
	}
	return nil
}

func (s *Setup) setUI(baseURL string) {
	if baseURL == "" {
		s.UIPath, s.UIURL = "", ""
		return
	}
	action := "source"
	code := s.Status
	if code == "configured" && s.LastFailure != nil {
		code = s.LastFailure.Code
	}
	if code == "needs_credential" || code == "needs_connection" || code == "access_denied" || code == "not_found_or_denied" {
		action = "connection"
	}
	if code == "invalid_rules" {
		action = "editor"
	}
	s.UIPath = "/?tab=rules&setup=" + action + "&studio=" + s.StudioID
	if u, err := url.Parse(baseURL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil {
		host := strings.ToLower(u.Hostname())
		if host == "0.0.0.0" {
			host = "127.0.0.1"
		}
		if host == "::" {
			host = "::1"
		}
		if localRulesHost(host) {
			if u.Port() != "" {
				u.Host = net.JoinHostPort(host, u.Port())
			} else {
				u.Host = host
				if strings.Contains(host, ":") {
					u.Host = "[" + host + "]"
				}
			}
			s.UIURL = u.Scheme + "://" + u.Host + s.UIPath
		}
	}
}

// Load guards retry against a different Studio folder before any network work.
func (w *Workspace) Load(ctx context.Context, request LoadRequest, baseURL string) (Document, error) {
	status := w.SetupStatus(baseURL)
	if err := status.CheckStudio(request.ExpectedStudioID); err != nil {
		return Document{Setup: &status}, err
	}
	doc, err := w.Resolve(ctx)
	if err != nil {
		status = w.SetupStatus(baseURL)
		status.Status, status.Message = failureCode(err), err.Error()
		status.setUI(baseURL)
	} else if !doc.Exists && request.Required {
		status.Status, status.Message = "not_configured", "Choose organization rules before continuing."
		err = setupFailure(status.Status, status.Message)
	} else if doc.Exists {
		status.Status, status.Message = "ready", ""
		status.Source = doc.SourceConfig
		status.LastFailure = nil
	}
	status.setUI(baseURL)
	doc.Setup = &status
	return doc, err
}
