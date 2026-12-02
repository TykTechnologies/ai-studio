package config

import "testing"

// Studio accepts the microgateway's ENABLE_METRICS as an alias for
// METRICS_ENABLED; the canonical name wins when both are set.
func TestMetricsEnabledAlias(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"default on", nil, true},
		{"canonical off", map[string]string{"METRICS_ENABLED": "false"}, false},
		{"alias off", map[string]string{"ENABLE_METRICS": "false"}, false},
		{"alias off numerically", map[string]string{"ENABLE_METRICS": "0"}, false},
		{"alias on", map[string]string{"ENABLE_METRICS": "true"}, true},
		{"canonical wins over alias (on)", map[string]string{"METRICS_ENABLED": "true", "ENABLE_METRICS": "false"}, true},
		{"canonical wins over alias (off)", map[string]string{"METRICS_ENABLED": "false", "ENABLE_METRICS": "true"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conf := LoadFrom(func(k string) string { return tc.env[k] })
			if conf.MetricsEnabled != tc.want {
				t.Errorf("MetricsEnabled = %v, want %v", conf.MetricsEnabled, tc.want)
			}
		})
	}
}
