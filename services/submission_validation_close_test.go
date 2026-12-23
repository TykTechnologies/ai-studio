package services

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/closingvendor"
)

// The connectivity test of a submitted data source closes the embedding client
// it builds.
func TestDatasourceConnectivityClosesItsEmbedder(t *testing.T) {
	v := closingvendor.Register(t)
	res, err := (&Service{}).TestDatasourceConnectivity(string(closingvendor.Name), "", "k", "m")
	require.NoError(t, err)
	assert.True(t, res.EmbedTestPassed, "%+v", res)
	assert.Equal(t, 1, v.Built())
	assert.Equal(t, 1, v.Closed())
	assert.Zero(t, v.Misused())
}
