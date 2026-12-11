package organizationrules

import "context"

type ConversionProgress struct {
	Phase     string `json:"phase"`
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
}

type conversionProgressKey struct{}

// Callbacks may run concurrently when batches finish in separate workers.
func WithConversionProgress(ctx context.Context, report func(ConversionProgress)) context.Context {
	return context.WithValue(ctx, conversionProgressKey{}, report)
}

func reportConversionProgress(ctx context.Context, phase string, completed, total int) {
	if report, ok := ctx.Value(conversionProgressKey{}).(func(ConversionProgress)); ok && report != nil {
		report(ConversionProgress{Phase: phase, Completed: completed, Total: total})
	}
}
