package api

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// swag reads the files of both editions and, for a route declared twice, keeps
// the one in the file whose name sorts last. Each route is declared once: the
// Enterprise handler documents it and says what Community Edition does
// differently.
func TestSwagger_EachRouteDeclaredOnce(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	router := regexp.MustCompile(`(?m)^//\s*@Router\s+(\S+\s+\[\w+\])`)
	declared := map[string]string{}
	for _, file := range files {
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, m := range router.FindAllStringSubmatch(string(src), -1) {
			route := m[1]
			if first, ok := declared[route]; ok {
				assert.Failf(t, "route declared twice", "%s in %s and %s", route, first, file)
			}
			declared[route] = file
		}
	}
	assert.NotEmpty(t, declared)
}
