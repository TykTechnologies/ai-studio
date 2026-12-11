package config

import (
	"reflect"
	"testing"
)

func TestLoadFrom_ProxyRequestLimits(t *testing.T) {
	vals := map[string]string{
		"PROXY_MAX_REQUEST_BODY_BYTES": "1048576",
		"PROXY_STRIP_CLIENT_HEADERS":   " X-Tenant-Secret , ,x-internal-*",
	}
	conf := LoadFrom(func(k string) string { return vals[k] })
	if conf.ProxyMaxRequestBodyBytes != 1048576 {
		t.Errorf("PROXY_MAX_REQUEST_BODY_BYTES: got %d", conf.ProxyMaxRequestBodyBytes)
	}
	if want := []string{"X-Tenant-Secret", "x-internal-*"}; !reflect.DeepEqual(conf.ProxyStripClientHeaders, want) {
		t.Errorf("PROXY_STRIP_CLIENT_HEADERS: got %q, want %q", conf.ProxyStripClientHeaders, want)
	}

	// Unset or invalid: the gateway's default (0) and no extra headers.
	conf = LoadFrom(func(k string) string { return map[string]string{"PROXY_MAX_REQUEST_BODY_BYTES": "64MiB"}[k] })
	if conf.ProxyMaxRequestBodyBytes != 0 || conf.ProxyStripClientHeaders != nil {
		t.Errorf("want defaults, got %d %q", conf.ProxyMaxRequestBodyBytes, conf.ProxyStripClientHeaders)
	}
}
