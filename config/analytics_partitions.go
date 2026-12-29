package config

import "fmt"

// Values of ANALYTICS_PARTITION_SIZE.
const (
	AnalyticsPartitionMonth = "month"
	AnalyticsPartitionDay   = "day"
)

func getAnalyticsPartitionSize(getenv func(string) string) (string, error) {
	switch v := getenv("ANALYTICS_PARTITION_SIZE"); v {
	case "":
		return AnalyticsPartitionMonth, nil
	case AnalyticsPartitionMonth, AnalyticsPartitionDay:
		return v, nil
	default:
		return AnalyticsPartitionMonth, fmt.Errorf("invalid ANALYTICS_PARTITION_SIZE %q: must be month or day", v)
	}
}
