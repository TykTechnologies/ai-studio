package cli

import (
	"bytes"
	"testing"
	"text/tabwriter"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The price of long cache writes is named after the vendor's lifetime.
func TestPrintPricingItem_LongCacheWrites(t *testing.T) {
	for vendor, lifetime := range map[string]string{"openai": "12 Hours", "anthropic": "1 Hour"} {
		var out bytes.Buffer
		w := tabwriter.NewWriter(&out, 0, 0, 1, ' ', 0)
		require.NoError(t, printPricingItem(map[string]interface{}{"vendor": vendor, "cache_write_1h_pt": 2.5e-6}, w))
		require.NoError(t, w.Flush())
		assert.Regexp(t, `(?m)^Cache Write Price, `+lifetime+` \(\$/MTok\): +\$2\.50$`, out.String())
	}
}
