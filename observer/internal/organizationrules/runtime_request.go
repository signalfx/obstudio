package organizationrules

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

func parseLocalRequestURI(path string) (*url.URL, error) {
	if !localPath(path) {
		return nil, errors.New("a local request path is required")
	}
	parsed, err := url.ParseRequestURI(path)
	if err != nil {
		return nil, fmt.Errorf("invalid request URI: %w", err)
	}
	return parsed, nil
}

// The supported Go/chi adapter uses chi's matcher so parameter, wildcard and
// regular-expression routes follow the same grammar as the application.
func matchGoChiRequestRoute(method, pattern string, requestURI *url.URL) (err error) {
	if pattern == "" {
		return nil
	}
	defer func() {
		if recover() != nil {
			err = errors.New("audited Go/chi route or test method is invalid")
		}
	}()
	router := chi.NewRouter()
	router.Method(method, pattern, http.NotFoundHandler())
	path := requestURI.RawPath
	if path == "" {
		path = requestURI.Path
	}
	if !router.Match(chi.NewRouteContext(), method, path) {
		return errors.New("test request path differs from audited Go/chi route")
	}
	return nil
}
