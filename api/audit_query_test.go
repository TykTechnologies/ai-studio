package api

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
)

// TAS-119: the actor type and the subject are filters of every audit query.
func TestParseAuditQuery_ActorTypeAndOnBehalfOf(t *testing.T) {
	parse := func(v url.Values) (audit.Query, error) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/api/v1/audit/records?"+v.Encode(), nil)
		return parseAuditQuery(c)
	}
	q, err := parse(url.Values{"actor_type": {" agent "}, "on_behalf_of": {"00u-alice"}})
	require.NoError(t, err)
	assert.Equal(t, audit.Query{ActorType: "agent", OnBehalfOf: "00u-alice"}, q)

	_, err = parse(url.Values{"actor_type": {strings.Repeat("a", 17)}})
	assert.EqualError(t, err, "actor_type is too long")
	for _, v := range []string{"user", "service_account", "agent"} {
		q, err = parse(url.Values{"actor_type": {v}})
		require.NoError(t, err, v)
		assert.Equal(t, v, q.ActorType)
	}
	for _, v := range []string{"bogus", "Agent"} {
		_, err = parse(url.Values{"actor_type": {v}})
		assert.EqualError(t, err, "invalid actor_type, expected user, service_account or agent", v)
	}
	long := strings.Repeat("a", 300)
	q, err = parse(url.Values{"on_behalf_of": {long}})
	require.NoError(t, err)
	assert.Equal(t, models.BoundTraceIdentity(long), q.OnBehalfOf, "as records hold it")
}
