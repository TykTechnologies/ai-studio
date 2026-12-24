package authidentity

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The recorded prior actors are bounded: a chain comes from a token, or from
// an edge.
func TestPriorActorsJSON_Bounded(t *testing.T) {
	c := &IdentityContext{Actor: &Principal{ID: "current"}}
	long := strings.Repeat("é\x00", 300)
	for i := range 40 {
		c.PriorActors = append(c.PriorActors, Principal{Issuer: long, ID: long + strconv.Itoa(i), Verification: VerificationVerified, ACR: "x"})
	}
	var got []map[string]string
	require.NoError(t, json.Unmarshal([]byte(c.PriorActorsJSON()), &got))
	require.Len(t, got, MaxPriorActors)
	assert.Equal(t, BoundID(long+"0"), got[0]["id"], "most recent first")
	assert.NotEqual(t, got[0]["id"], got[1]["id"], "cut values stay distinct")
	for _, p := range got {
		assert.Len(t, p, 2, "issuer and id only")
		assert.LessOrEqual(t, len(p["iss"]), 255)
		assert.LessOrEqual(t, len(p["id"]), 255)
		assert.NotContains(t, p["id"], "\x00")
	}

	c.PriorActors = nil
	assert.Empty(t, c.PriorActorsJSON())
	assert.Empty(t, (*IdentityContext)(nil).PriorActorsJSON())
}
