package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAnalyticsPartitionSize(t *testing.T) {
	load := func(v string) *AppConf {
		return LoadFrom(func(k string) string {
			if k == "ANALYTICS_PARTITION_SIZE" {
				return v
			}
			return ""
		})
	}
	for value, want := range map[string]string{"": "month", "month": "month", "day": "day"} {
		conf := load(value)
		assert.Equal(t, want, conf.AnalyticsPartitionSize, "%q", value)
		if err := conf.Err(); err != nil {
			assert.NotContains(t, err.Error(), "ANALYTICS_PARTITION_SIZE", "%q", value)
		}
	}
	for _, value := range []string{"week", "days", "DAY", "1", " "} {
		assert.ErrorContains(t, load(value).Err(), "ANALYTICS_PARTITION_SIZE", "%q", value)
	}
}
