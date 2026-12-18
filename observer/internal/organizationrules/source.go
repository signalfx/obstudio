package organizationrules

import (
	"context"
	"errors"
	"reflect"
)

// SourceAdapter supplies a complete source inventory and immutable revision.
// Implementations also enforce revision syntax and an unchanged CI checkout.
// Authentication, fetching source, and publishing CI results belong to the
// repository integration, outside rule evaluation and telemetry capture.
type SourceAdapter interface {
	Revision(context.Context, string) (string, error)
	Files(context.Context, string) ([]string, error)
	ValidateRevision(string) error
	RequireClean(context.Context, string) error
}

type sourceAdapterKey struct{}
type sourceAdapterSelection struct{ adapter SourceAdapter }

// WithSourceAdapter scopes an integration's source adapter to one run. The
// installed CLI uses Git unless a trusted Go integration supplies an adapter.
func WithSourceAdapter(ctx context.Context, adapter SourceAdapter) context.Context {
	if adapter != nil {
		value := reflect.ValueOf(adapter)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				adapter = nil
			}
		}
	}
	return context.WithValue(ctx, sourceAdapterKey{}, sourceAdapterSelection{adapter: adapter})
}

func sourceAdapter(ctx context.Context) SourceAdapter {
	if selection, ok := ctx.Value(sourceAdapterKey{}).(sourceAdapterSelection); ok {
		if selection.adapter == nil {
			return unavailableSourceAdapter{}
		}
		return selection.adapter
	}
	return GitSourceAdapter{}
}

type unavailableSourceAdapter struct{}

var errSourceAdapterUnavailable = errors.New("selected source adapter is unavailable")

func (unavailableSourceAdapter) Revision(context.Context, string) (string, error) {
	return "", errSourceAdapterUnavailable
}
func (unavailableSourceAdapter) Files(context.Context, string) ([]string, error) {
	return nil, errSourceAdapterUnavailable
}
func (unavailableSourceAdapter) ValidateRevision(string) error {
	return errSourceAdapterUnavailable
}
func (unavailableSourceAdapter) RequireClean(context.Context, string) error {
	return errSourceAdapterUnavailable
}

func SourceFiles(ctx context.Context, directory string) ([]string, error) {
	return sourceAdapter(ctx).Files(ctx, directory)
}

func ValidateSourceRevision(ctx context.Context, revision string) error {
	return sourceAdapter(ctx).ValidateRevision(revision)
}

// CurrentSourceRevision reads the checkout revision without hashing source files.
func CurrentSourceRevision(ctx context.Context, directory string) (string, error) {
	return sourceAdapter(ctx).Revision(ctx, directory)
}

func RequireCleanSource(ctx context.Context, directory string) error {
	return sourceAdapter(ctx).RequireClean(ctx, directory)
}
