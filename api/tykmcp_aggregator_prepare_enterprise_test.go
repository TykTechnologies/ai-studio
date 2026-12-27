//go:build enterprise

package api

import (
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The handlers find AggregatorPreparer with a type assertion, so a method that
// no longer matches would not fail the build.
func TestAggregatorPreparation_EnterpriseServiceImplementsIt(t *testing.T) {
	require.True(t, tykmcp.IsEnterpriseAvailable())
	svc := tykmcp.NewService(tykmcp.Deps{DB: apitest.SetupTestDB(t)})
	t.Cleanup(svc.Stop)
	assert.Implements(t, (*tykmcp.AggregatorPreparer)(nil), svc)
}
