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
	inventory.Routes[0].Route = "/orders/{id}"
	for _, broken := range []string{"", "resource", "span", "metric", "log"} {
		t.Run("broken_"+broken, func(t *testing.T) {
			plan := Plan(file, inventory, bindings)
			inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: ".", Env: map[string]string{"BROKEN": broken}}}}
			for _, target := range []string{"app", "get-orders"} {
				inputs.Requests = append(inputs.Requests, RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders/42", ExpectedStatus: 200}, RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders/42?error=1", ExpectedStatus: 500})
			}
			if err := Run(context.Background(), "testdata/chi", &plan, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, nil); err != nil {
				t.Fatal(err)
			}
			plan.Finish(bindings)
			want := "PASS"
			if broken != "" {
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
