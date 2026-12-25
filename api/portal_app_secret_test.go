package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An App key secret reaches a response only through portalAppSecret (the
// portal and /common) or the admin credentials routes, so a new route that
// answers with one cannot skip the agent rule (znqr.277). A read that only
// tests for an empty secret is fine; add a file here only for an admin
// route or a key returned once by design.
func TestAppKeySecretReadsGoThroughTheHelper(t *testing.T) {
	allowed := map[string]string{
		"portal_app_secret.go":              "the helper",
		"credential_handlers.go":            "admin credentials routes (authz credentials)",
		"portal_agent_register_handlers.go": "the registration's key, returned once",
	}
	read := regexp.MustCompile(`\b(?:[cC]redential|cred|[kK]ey)\.Secret\b`)
	emptyTest := regexp.MustCompile(`\b(?:[cC]redential|cred|[kK]ey)\.Secret\s*(?:==|!=)\s*""`)
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if _, ok := allowed[f]; ok {
			continue
		}
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for i, line := range strings.Split(string(b), "\n") {
			if read.MatchString(emptyTest.ReplaceAllString(line, "")) {
				assert.Failf(t, "an App key secret read outside portalAppSecret", "%s:%d: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
