package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTrustedProxies(t *testing.T) {
	load := func(v string) *AppConf {
		return LoadFrom(func(k string) string { return map[string]string{"TRUSTED_PROXIES": v}[k] })
	}
	assert.Equal(t, "10.0.0.0/8", load("10.0.0.0/8").TrustedProxies)
	assert.NoError(t, load("").Err())
	assert.ErrorContains(t, load("lb.example.com").Err(), "TRUSTED_PROXIES", "Studio doesn't start with a value that it can't read")
}
