package tests

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The chart refuses to render without config.tykAiSecretKey, and in control
// mode without the edge keys (rendered here without helmRequiredKeys).
func TestHelmRequiresSecretKeys(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed; skipping chart render tests")
	}
	chart, err := filepath.Abs(microgatewayChartPath)
	require.NoError(t, err)
	render := func(args ...string) (string, error) {
		out, err := exec.Command(helm, append([]string{"template", "test", chart}, args...)...).CombinedOutput()
		return string(out), err
	}

	out, err := render()
	require.Error(t, err)
	assert.Contains(t, out, "config.tykAiSecretKey is required")

	out, err = render("--set", "config.tykAiSecretKey=k", "--set", "config.gatewayMode=control", "--set", "microgateway.enabled=false")
	require.Error(t, err)
	assert.Contains(t, out, "config.grpcAuthToken is required")

	out, err = render("--set", "config.tykAiSecretKey=k", "--set", "config.gatewayMode=control", "--set", "config.grpcAuthToken=t", "--set", "microgateway.enabled=false")
	require.Error(t, err)
	assert.Contains(t, out, "config.microgatewayEncryptionKey is required")
}
