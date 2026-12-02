package ratelimit

import (
	"os/exec"
	"strings"
	"testing"
)

// The engine has no plugin SDK, gRPC proto or Microgateway dependency, so
// the gateway and its tests can use it on its own.
func TestNoPluginOrGatewayDependencies(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	const mod = "github.com/TykTechnologies/midsommar/v2/"
	for _, dep := range strings.Fields(string(out)) {
		for _, banned := range []string{mod + "pkg/plugin_sdk", mod + "proto", mod + "microgateway", "google.golang.org/grpc"} {
			if dep == banned || strings.HasPrefix(dep, banned+"/") {
				t.Errorf("pkg/ratelimit depends on %s", dep)
			}
		}
	}
}
