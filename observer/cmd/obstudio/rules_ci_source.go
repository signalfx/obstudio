package main

import (
	"context"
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
	return organizationrules.WriteCIGateReport(path, ciReportSource(ctx, report))
}

func ciReportSource(ctx context.Context, report organizationrules.CIGateReport) organizationrules.CIGateReport {
	if selected, ok := ctx.Value(ciSourceKey{}).(ciSourceSnapshot); ok {
		report.RulesSource = selected.Source
	}
	return report
}
