package organizationrules

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestGoChiSDKRelease(t *testing.T) {
	if os.Getenv("OBSTUDIO_GO_CHI_RELEASE") != "1" {
		t.Skip("set OBSTUDIO_GO_CHI_RELEASE=1 for the real Go/chi SDK release check")
	}
	file, inventory, bindings, _ := verificationFixture(t)
	bindings = runtimeSourceBindings(t, "testdata/chi", bindings)
	inventory.CodeHash = bindings.Code
	inventory.Routes[0].Route = "/orders/{id}"
	for _, broken := range []string{"", "observed_timestamp_only", "slow_request", "resource", "span", "metric", "log"} {
		t.Run("broken_"+broken, func(t *testing.T) {
			plan := Plan(file, inventory, bindings)
			inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: ".", Env: map[string]string{"BROKEN": broken}}}}
			for _, target := range []string{"app", "get-orders"} {
				inputs.Requests = append(inputs.Requests, RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders/42", ExpectedStatus: 200}, RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders/42?error=1", ExpectedStatus: 500})
			}
			if err := RunChecks(context.Background(), "testdata/chi", &plan, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, nil); err != nil {
				t.Fatal(err)
			}
			plan.Finish(bindings)
			want := "PASS"
			if broken != "" && broken != "observed_timestamp_only" && broken != "slow_request" {
				want = "FAIL"
			}
			if plan.Status != want {
				for _, c := range plan.Checks {
					t.Logf("%s: %+v", c.Rule.ID, c.Attempts)
				}
				t.Fatalf("got %s, expected %s", plan.Status, want)
			}
		})
	}
}

func TestGoChiSDKConfiguredRequestTimeout(t *testing.T) {
	if os.Getenv("OBSTUDIO_GO_CHI_RELEASE") != "1" {
		t.Skip("set OBSTUDIO_GO_CHI_RELEASE=1 for the real Go/chi SDK release check")
	}
	app, cleanup, err := prepareGoApplication(context.Background(), "testdata/chi", ApplicationInput{GoPackage: ".", Env: map[string]string{"BROKEN": "slow_request"}}, RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	target := Target{ID: "orders", ServiceID: "app", Service: "orders", Method: "GET", Route: "/orders/{id}"}
	inventory := &Inventory{Complete: true, CodeHash: "fixture", Routes: []Target{target}}
	capture, err := captureRequest(context.Background(), "testdata/chi", app, RequestInput{Method: "GET", Path: "/orders/42", Case: "success", ExpectedStatus: 200}, target, inventory, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1})
	if err == nil || capture.Complete {
		t.Fatal("request exceeded its configured deadline", err, capture)
	}
}
