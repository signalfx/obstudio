package organizationrules

import (
	"net/url"
	"testing"
)

func TestGoChiRequestUsesFullOwningApplicationRoutes(t *testing.T) {
	wildcard := Target{ID: "wildcard", ServiceID: "app", Service: "orders", Method: "GET", Route: "/users/*"}
	profile := Target{ID: "profile", ServiceID: "app", Service: "orders", Method: "GET", Route: "/users/{userID}/profile"}
	for _, test := range []struct {
		name, path string
		routes     []Target
		complete   bool
		wantError  bool
	}{
		{"wildcard", "/users/123/other", []Target{wildcard, profile}, true, false},
		{"specific-handler-wins", "/users/123/profile", []Target{wildcard, profile}, true, true},
		{"different-method", "/users/123/profile", []Target{wildcard, {ID: "post", ServiceID: "app", Service: "orders", Method: "POST", Route: profile.Route}}, true, false},
		{"different-app", "/users/123/profile", []Target{wildcard, {ID: "other", ServiceID: "other", Service: "other", Method: "GET", Route: profile.Route}}, true, false},
		{"missing-target", "/users/123/other", []Target{profile}, true, true},
		{"incomplete", "/users/123/other", []Target{wildcard}, false, true},
		{"duplicate", "/users/123/other", []Target{wildcard, wildcard}, true, true},
		{"malformed", "/users/123/other", []Target{wildcard, {ID: "broken", ServiceID: "app", Service: "orders", Method: "GET", Route: "/broken/{id"}}, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request, err := url.ParseRequestURI(test.path)
			if err != nil {
				t.Fatal(err)
			}
			err = matchGoChiRequestRoute("GET", wildcard, &Inventory{Complete: test.complete, CodeHash: "current", Routes: test.routes}, request)
			if (err != nil) != test.wantError {
				t.Fatal("route dispatch result", err)
			}
		})
	}
	request, _ := url.ParseRequestURI("/users/123")
	for _, routes := range [][]Target{
		{{ID: "one", ServiceID: "app", Service: "orders", Method: "GET", Route: "/users/{id:[0-9]+}"}, {ID: "two", ServiceID: "app", Service: "orders", Method: "GET", Route: "/users/{other:[0-9]{3}}"}},
		{{ID: "one", ServiceID: "app", Service: "orders", Method: "GET", Route: "/users/{id}"}, {ID: "two", ServiceID: "app", Service: "orders", Method: "GET", Route: "/users/{other}"}},
	} {
		if err := matchGoChiRequestRoute("GET", routes[0], &Inventory{Complete: true, CodeHash: "current", Routes: routes}, request); err == nil {
			t.Fatal("registration-order-dependent routes were accepted", routes)
		}
	}
	for _, item := range []struct {
		path, target string
		patterns     []string
	}{
		{"/r/a-b", "/r/{left:[a-z]+}-{right}", []string{"/r/{value:[a-z-]+}", "/r/{left:[a-z]+}-{right}", "/r/{value:.*}"}},
		{"/r/a-b.c/target", "/r/{left}-{right}/target", []string{"/r/{left}-{right}/unused", "/r/{left}.{right}/target", "/r/{left}-{right}/target"}},
	} {
		var routes []Target
		var target Target
		for _, pattern := range item.patterns {
			route := Target{ID: pattern, ServiceID: "app", Service: "orders", Method: "GET", Route: pattern}
			routes = append(routes, route)
			if pattern == item.target {
				target = route
			}
		}
		request, _ := url.ParseRequestURI(item.path)
		if err := matchGoChiRequestRoute("GET", target, &Inventory{Complete: true, CodeHash: "current", Routes: routes}, request); err == nil {
			t.Fatal("three-way registration ambiguity was accepted", routes)
		}
	}
}
