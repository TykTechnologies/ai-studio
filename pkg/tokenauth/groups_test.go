package tokenauth

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

func TestGroupsOf(t *testing.T) {
	delegated := &authidentity.IdentityContext{Actor: &authidentity.Principal{ID: "agent"}}
	for name, tc := range map[string]struct {
		claims map[string]any
		id     *authidentity.IdentityContext
		want   TokenGroups
	}{
		"groups":                   {map[string]any{"groups": []any{"eng"}, "iat": json.Number("1700000000"), "exp": json.Number("1700003600")}, nil, TokenGroups{Values: []string{"eng"}, IssuedAt: 1700000000, ExpiresAt: 1700003600}},
		"none":                     {map[string]any{"iat": 1700000000.5}, nil, TokenGroups{IssuedAt: 1700000000}},
		"empty":                    {map[string]any{"groups": []any{}}, delegated, TokenGroups{Values: []string{}}},
		"delegated":                {map[string]any{}, delegated, TokenGroups{Keep: true}},
		"delegated, with groups":   {map[string]any{"groups": "eng"}, delegated, TokenGroups{Values: []string{"eng"}}},
		"left out":                 {map[string]any{"_claim_names": map[string]any{"groups": "src1"}}, nil, TokenGroups{Keep: true}},
		"another claim left out":   {map[string]any{"_claim_names": map[string]any{"roles": "src1"}}, nil, TokenGroups{}},
		"hasgroups":                {map[string]any{"hasgroups": true}, nil, TokenGroups{Keep: true}},
		"hasgroups as text":        {map[string]any{"hasgroups": "true"}, nil, TokenGroups{Keep: true}},
		"hasgroups false":          {map[string]any{"hasgroups": false}, nil, TokenGroups{}},
		"an iat that is no number": {map[string]any{"iat": "soon"}, nil, TokenGroups{}},
		"a negative iat":           {map[string]any{"iat": json.Number("-5")}, nil, TokenGroups{}},
		"a huge iat":               {map[string]any{"iat": json.Number("1e300")}, nil, TokenGroups{}},
	} {
		assert.Equal(t, tc.want, GroupsOf(&Result{Claims: tc.claims, Identity: tc.id}, "groups"), name)
	}
}

func TestMapGroups(t *testing.T) {
	m := map[string]uint{"eng": 7, "ops": 3, "dev": 7}
	assert.Equal(t, []uint{3, 7}, MapGroups([]string{"eng", " ops ", "dev", "x"}, m, 9))
	assert.Equal(t, []uint{9}, MapGroups([]string{"x"}, m, 9))
	assert.Equal(t, []uint{}, MapGroups(nil, m, 0))
}
