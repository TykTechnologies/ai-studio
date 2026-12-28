package models

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/stretchr/testify/assert"
)

func TestBindingAssurances(t *testing.T) {
	want := map[string][]authidentity.Assurance{
		AppBindingKey:          {authidentity.AssuranceKey},
		AppBindingTokenClient:  {authidentity.AssuranceJWT, authidentity.AssuranceDelegated},
		AppBindingTokenSubject: {authidentity.AssuranceJWT, authidentity.AssuranceDelegated},
		AppBindingEntraAgent:   {authidentity.AssuranceJWT, authidentity.AssuranceDelegated},
		AppBindingOAuthClient:  {authidentity.AssuranceDelegated},
		AppBindingCIMD:         {authidentity.AssuranceDelegated},
		AppBindingSPIFFE:       {authidentity.AssuranceAttested},
	}
	for _, kind := range AppBindingKinds {
		levels, ok := want[kind]
		assert.True(t, ok, "binding kind %q has no expected assurance levels: map it in BindingAssurances and here", kind)
		assert.NotEmpty(t, BindingAssurances(kind), kind)
		assert.Equal(t, levels, BindingAssurances(kind), kind)
	}
	assert.Empty(t, BindingAssurances("new_kind"), "an unknown kind gets no level rather than a guess")
}
