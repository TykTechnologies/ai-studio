package studio

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNewRefusesMissingOrPlaceholderSecretKey: Studio does not start without
// a real TYK_AI_SECRET_KEY, because values stored under no key or a published
// placeholder are readable by anyone.
func TestNewRefusesMissingOrPlaceholderSecretKey(t *testing.T) {
	for name, key := range map[string]string{
		"empty":       "",
		"blank":       "   ",
		"placeholder": "your-secret-key-here",
		"quickstart":  "__REPLACE_WITH_SECRET_KEY__",
	} {
		t.Run(name, func(t *testing.T) {
			opts := newTestOptions(t)
			opts.Config.SecretKey = key
			s, err := New(opts)
			require.Error(t, err)
			require.Nil(t, s)
			require.Contains(t, err.Error(), "openssl rand -hex 32")
		})
	}
}
