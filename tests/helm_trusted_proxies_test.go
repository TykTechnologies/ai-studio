package tests

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Studio and the gateway can have different proxies in front, so each chart
// has its own value.
func TestHelmTrustedProxies(t *testing.T) {
	assert.Equal(t, "", lookup(t, readValues(t, "../helm/values.yaml"), "config", "trustedProxies"))
	assert.Equal(t, "", lookup(t, readValues(t, "../helm/charts/microgateway/values.yaml"), "config", "trustedProxies"))
	assert.NotContains(t, helmTemplate(t), "TRUSTED_PROXIES", "unset leaves the default")

	studio := helmTemplate(t, "--set", `config.trustedProxies=203.0.113.0/24\,10.0.0.5`)
	assert.Equal(t, "203.0.113.0/24,10.0.0.5", studioConfig(t, studio)["TRUSTED_PROXIES"])
	assert.Equal(t, 1, strings.Count(studio, "TRUSTED_PROXIES:"), "only Studio")

	gateway := helmTemplate(t, "--set", "microgateway.config.trustedProxies=none")
	assert.NotContains(t, studioConfig(t, gateway), "TRUSTED_PROXIES")
	assert.Contains(t, gateway, `TRUSTED_PROXIES: "none"`)
}
