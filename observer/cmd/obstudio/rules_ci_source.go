package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

type ciSourceKey struct{}
type ciSourceSnapshot struct {
	Path   string
	Source *organizationrules.RulesSource
}

func resolveCIRules(ctx context.Context, protected string) (ciSourceSnapshot, error) {
	w := organizationrules.NewWorkspace(protected)
	cfg, err := w.SourceConfig()
	if err != nil {
		return ciSourceSnapshot{}, err
	}
	if cfg.Mode == "remote" {
		doc, err := w.Resolve(ctx)
		return ciSourceSnapshot{doc.Path, doc.RulesSource}, err
	}
	path := filepath.Join(protected, "rules.yaml")
	raw, err := readCommandFile(path, organizationrules.MaxBytes)
	if err != nil {
		return ciSourceSnapshot{}, err
	}
	source := readRulesSource(path)
	if source == nil {
		source = &organizationrules.RulesSource{Mode: "local", Path: path, FetchedAt: time.Now().UTC()}
	}
	doc, err := w.Snapshot(raw, source)
	return ciSourceSnapshot{doc.Path, doc.RulesSource}, err
}
func ciRulesPath(ctx context.Context, protected string) string {
	if selected, ok := ctx.Value(ciSourceKey{}).(ciSourceSnapshot); ok {
		return selected.Path
	}
	return filepath.Join(protected, "rules.yaml")
}
func writeCISourceReport(ctx context.Context, path string, report organizationrules.CIGateReport) error {
	if selected, ok := ctx.Value(ciSourceKey{}).(ciSourceSnapshot); ok {
		report.RulesSource = selected.Source
		for _, name := range []string{"otel-audit.json", "otel-verify.json", "otel-instrumentation.json"} {
			target := filepath.Join(filepath.Dir(path), name)
			raw, err := organizationrules.ReadReport(target)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return err
			}
			// The report writers retain all other sections and input bindings.
			if len(raw) > 0 {
				if err = mergeRulesSource(target, selected.Source); err != nil {
					return err
				}
			}
		}
	}
	return organizationrules.WriteCIGateReport(path, report)
}

func mergeRulesSource(path string, source *organizationrules.RulesSource) error {
	raw, err := organizationrules.ReadReport(path)
	if err != nil {
		return err
	}
	var sections map[string]json.RawMessage
	if err = json.Unmarshal(raw, &sections); err != nil {
		return err
	}
	var org map[string]json.RawMessage
	if data := sections["organization_rules"]; len(data) > 0 {
		if err = json.Unmarshal(data, &org); err != nil {
			return err
		}
	} else {
		return nil
	}
	if org == nil {
		return nil
	}
	org["rulesSource"], _ = json.Marshal(source)
	return organizationrules.MergeSection(path, "organization_rules", org)
}

func ciReportSource(ctx context.Context, report organizationrules.CIGateReport) organizationrules.CIGateReport {
	if selected, ok := ctx.Value(ciSourceKey{}).(ciSourceSnapshot); ok {
		report.RulesSource = selected.Source
	}
	return report
}
