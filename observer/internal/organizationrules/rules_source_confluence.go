package organizationrules

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

type documentConversionDisabled struct{}

const confluenceConversionVersion = 7

// Report-only CI may fetch the document and reuse a matching conversion, but
// must never invoke a model to convert a changed document.
func WithoutDocumentConversion(ctx context.Context) context.Context {
	return context.WithValue(ctx, documentConversionDisabled{}, true)
}

func (w *Workspace) resolveConfluence(ctx context.Context, cfg SourceConfig) (Document, error) {
	var source SourceDocument
	var err error
	if cfg.Connection != "" {
		store, e := w.Documents()
		if e != nil {
			return Document{}, setupFailure("needs_connection", e.Error())
		}
		source, err = store.Read(ctx, cfg.URL, cfg.Connection)
	} else {
		var server string
		server, _, err = confluencePage(cfg.URL)
		if err == nil {
			token := ""
			kind := "confluence-datacenter"
			u, _ := url.Parse(server)
			if u.Hostname() == "atlassian.net" || strings.HasSuffix(u.Hostname(), ".atlassian.net") {
				kind = "confluence-public-cloud"
			} else if os.Getenv("OBSTUDIO_CONFLUENCE_SERVER_URL") == server {
				token = os.Getenv("OBSTUDIO_CONFLUENCE_TOKEN")
			}
			source, err = readConfluencePage(ctx, cfg.URL, DocumentConnection{Provider: kind, ServerURL: server}, token)
		}
	}
	if err != nil {
		return Document{}, err
	}
	return w.convertRemoteDocument(ctx, cfg, source, RulesSource{Mode: "remote", Provider: "confluence", URL: cfg.URL, Path: cfg.URL, DocumentVersion: source.Version, FetchedAt: time.Now().UTC()})
}

func (w *Workspace) convertRemoteDocument(ctx context.Context, cfg SourceConfig, source SourceDocument, origin RulesSource) (Document, error) {
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	label := "Document"
	if origin.Provider == "confluence" {
		label = "Confluence"
	}
	input, _ := json.Marshal(struct {
		Name, Format, Content string
		Issues                []ConversionIssue
	}{source.Name, source.Format, source.Content, source.Issues})
	hash := Digest(input)
	origin.DocumentHash, origin.ConversionVersion = hash, confluenceConversionVersion
	if rules, ok := documentRulesYAML(source); ok {
		origin.ConversionVersion = 0
		return w.activateInspectedSource(ctx, cfg, rules, origin)
	}
	// ReadStatus only reads a validated cached file. It never contacts Confluence.
	cached, cacheErr := w.ReadStatus()
	if ctx.Err() != nil {
		return Document{}, ctx.Err()
	}
	if cacheErr == nil && cached.Exists && cached.RulesSource != nil && cached.RulesSource.DocumentHash == hash && cached.RulesSource.ConversionVersion == confluenceConversionVersion && len(cached.Diagnostics) == 0 {
		return w.activateSource(ctx, cfg, []byte(cached.YAML), origin)
	}
	if disabled, _ := ctx.Value(documentConversionDisabled{}).(bool); disabled {
		return Document{}, fmt.Errorf("%s rules need conversion, but LLM is disabled; provide a matching converted rules cache or use a YAML rules URL", label)
	}
	if cfg.Agent == "" {
		return Document{}, setupFailure("needs_conversion", "This file is a document. Choose a coding agent and model to convert it to rules.")
	}
	converter := w.RemoteDocumentConverter
	if converter == nil {
		converter = func(ctx context.Context, agent string, source SourceDocument) (Conversion, error) {
			return Convert(ctx, agent, source, nil)
		}
	}
	ctx, err := WithConversionModel(ctx, cfg.Model)
	if err != nil {
		return Document{}, err
	}
	ctx, err = WithConversionEffort(ctx, cfg.Effort)
	if err != nil {
		return Document{}, err
	}
	converted, err := converter(ctx, cfg.Agent, source)
	if err != nil {
		return Document{}, fmt.Errorf("%s conversion failed; check the selected coding agent and retry", label)
	}
	if ctx.Err() != nil {
		return Document{}, ctx.Err()
	}
	w.SetConversion(converted)
	if converted.Coverage.Completeness != "accounted" || conversionUnfinished(converted) || converted.Coverage.Unreadable > 0 || len(converted.Diagnostics) > 0 || converted.Status == "no_requirements" {
		for _, attempt := range converted.Attempts {
			if strings.HasPrefix(attempt.Status, "agent_") {
				label := "Codex"
				if cfg.Agent == "claude-code" {
					label = "Claude Code"
				}
				return Document{Conversion: &converted}, fmt.Errorf("%s could not convert the document. %s", label, conversionFailureReason(attempt.Status))
			}
		}
		return Document{Conversion: &converted}, incompleteSourceConversion(label, converted)
	}
	for _, issue := range converted.Issues {
		if issue.Kind == "unreadable" {
			return Document{Conversion: &converted}, fmt.Errorf("%s includes unread document content; provide its requirements before continuing", label)
		}
	}
	return w.activateSource(ctx, cfg, []byte(converted.YAML), origin)
}

// A page containing other text must go through conversion so examples cannot
// replace requirements or exceptions written outside the rules block.
func documentRulesYAML(source SourceDocument) (Document, bool) {
	issues, err := documentContentIssues(source)
	if err != nil || len(issues) > 0 {
		return Document{}, false
	}
	text, err := sourceText(source)
	if err != nil {
		return Document{}, false
	}
	text = strings.TrimSpace(text)
	lines := strings.Split(text, "\n")
	literal, rulesLanguage := false, false
	if len(lines) >= 3 && len(lines[0]) >= 3 && (lines[0][0] == '`' || lines[0][0] == '~') {
		char := lines[0][:1]
		count := len(lines[0]) - len(strings.TrimLeft(lines[0], char))
		language := strings.ToLower(strings.TrimSpace(lines[0][count:]))
		closesFence := func(line string) bool {
			line = strings.TrimRight(line, " \t\r")
			markers := strings.TrimLeft(line, " \t")
			return len(line)-len(markers) <= 3 && len(markers) >= count && strings.Trim(markers, char) == ""
		}
		if count < 3 || (language != "" && language != "yaml" && language != "yml" && language != "json") || !closesFence(lines[len(lines)-1]) {
			return Document{}, false
		}
		for _, line := range lines[1 : len(lines)-1] {
			if closesFence(line) {
				return Document{}, false
			}
		}
		text = strings.Join(lines[1:len(lines)-1], "\n")
		literal, rulesLanguage = true, language != ""
	}
	if !literal {
		return Document{}, false
	}
	raw := []byte(text)
	parsed, parseErr := decodeRulesDocument(raw)
	if !rulesNodeHasAPIVersion(&parsed) && !(literal && rulesLanguage && parseErr != nil) {
		return Document{}, false
	}
	return inspectDecodedRules(raw, &parsed, parseErr), true
}

func confluenceIncompleteConversion(converted Conversion) error {
	return incompleteSourceConversion("Confluence", converted)
}

func incompleteSourceConversion(label string, converted Conversion) error {
	var reasons []string
	if count := converted.Coverage.ByOutcome["not_processed"]; count > 0 {
		reasons = append(reasons, fmt.Sprintf("%d document sections did not finish converting", count))
		// A successful retry supersedes the earlier attempt for that batch.
		latest := map[int]string{}
		for _, attempt := range converted.Attempts {
			latest[attempt.Batch] = attempt.Status
		}
		for _, status := range latest {
			if status == "deadline" || status == "agent_deadline" {
				reasons[len(reasons)-1] += " because the coding agent reached its time limit"
				break
			}
		}
	}
	if converted.Coverage.Unreadable > 0 {
		reasons = append(reasons, "linked or embedded content was not read")
	}
	if len(converted.Diagnostics) > 0 {
		reasons = append(reasons, "the draft has rule validation errors")
	}
	if converted.Status == "no_requirements" {
		reasons = append(reasons, "the page contains no adopted telemetry requirements")
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "some requirements need clarification")
	}
	return fmt.Errorf("%s conversion is incomplete: %s. Review the original document before using the draft", label, strings.Join(reasons, "; "))
}
