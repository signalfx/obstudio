package organizationrules

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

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
func matchGoChiRequestRoute(method string, target Target, inventory *Inventory, requestURI *url.URL) (err error) {
	if target.Route == "" {
		return nil
	}
	if inventory == nil || !inventory.Complete || inventory.CodeHash == "" {
		return errors.New("complete current route inventory is required to verify the request target")
	}
	defer func() {
		if recover() != nil {
			err = errors.New("audited Go/chi route or test method is invalid")
		}
	}()
	path := requestURI.RawPath
	if path == "" {
		path = requestURI.Path
	}
	routes := []Target{}
	member := false
	patterns := map[string]bool{}
	for _, route := range inventory.Routes {
		if route.ServiceID != target.ServiceID || route.Service != target.Service {
			continue
		}
		key := route.Method + " " + route.Route
		if patterns[key] {
			return errors.New("audited Go/chi route registrations are ambiguous")
		}
		patterns[key] = true
		routes = append(routes, route)
		if route.ID == target.ID && route.Method == target.Method && route.Route == target.Route {
			member = true
		}
	}
	if !member {
		return errors.New("test target is not in the current audited route inventory")
	}
	matching := []Target{}
	regexMatches := 0
	for _, route := range routes {
		if findGoChiRoute([]Target{route}, method, path, false) == "" {
			continue
		}
		matching = append(matching, route)
		if hasGoChiRegexp(route.Route) {
			regexMatches++
		}
	}
	literal := !strings.ContainsAny(target.Route, "{*")
	if regexMatches > 1 && !literal {
		return errors.New("overlapping Go/chi regular-expression routes need an unambiguous request target")
	}
	for _, route := range matching {
		if route.ID == target.ID {
			continue
		}
		for _, reverse := range []bool{false, true} {
			if findGoChiRoute([]Target{target, route}, method, path, reverse) != target.Route {
				return errors.New("test request does not uniquely select the audited Go/chi route")
			}
		}
	}
	// Inventory records full patterns, without registration order. Both orders
	// must select the same endpoint before a request can prove that target.
	for _, reverse := range []bool{false, true} {
		if findGoChiRoute(routes, method, path, reverse) != target.Route {
			return errors.New("test request does not uniquely select the audited Go/chi route")
		}
	}
	return nil
}

func hasGoChiRegexp(pattern string) bool {
	for {
		_, parameter, found := strings.Cut(pattern, "{")
		if !found {
			return false
		}
		value, rest, _ := strings.Cut(parameter, "}")
		if strings.Contains(value, ":") {
			return true
		}
		pattern = rest
	}
}

func findGoChiRoute(routes []Target, method, path string, reverse bool) string {
	router := chi.NewRouter()
	for n := range routes {
		i := n
		if reverse {
			i = len(routes) - 1 - n
		}
		route := routes[i]
		router.Method(route.Method, route.Route, http.NotFoundHandler())
	}
	return router.Find(chi.NewRouteContext(), method, path)
}
