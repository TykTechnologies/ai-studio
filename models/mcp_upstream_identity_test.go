package models

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The upstream_identity column is display data: no field of
// MCPUpstreamIdentity, at any depth, may hold a credential (a client
// secret, a static or actor token value, a header value, a password).
func TestMCPUpstreamIdentity_HasNoSecretField(t *testing.T) {
	forbidden := []string{"secret", "password", "private", "value"}
	var walk func(typ reflect.Type, path string)
	seen := map[reflect.Type]bool{}
	walk = func(typ reflect.Type, path string) {
		for typ.Kind() == reflect.Ptr || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			tag := strings.Split(f.Tag.Get("json"), ",")[0]
			name := strings.ToLower(f.Name + " " + tag)
			for _, frag := range forbidden {
				assert.NotContains(t, name, frag, "%s.%s", path, f.Name)
			}
			// A token field is allowed only as an endpoint URL or a type URN.
			if strings.Contains(name, "token") {
				assert.True(t, strings.Contains(name, "endpoint") || strings.Contains(name, "type"), "%s.%s may hold a token", path, f.Name)
			}
			walk(f.Type, path+"."+f.Name)
		}
	}
	walk(reflect.TypeOf(MCPUpstreamIdentity{}), "MCPUpstreamIdentity")
	require.True(t, seen[reflect.TypeOf(MCPActorToken{})], "the walk reaches the actor token")
}

func TestMCPServer_UpstreamIdentityRoundTrip(t *testing.T) {
	var m MCPServer
	assert.Nil(t, m.UpstreamIdentity())
	in := &MCPUpstreamIdentity{Mode: MCPUpstreamTokenExchange, Scheme: "oauth21", Providers: []MCPTokenExchangeProvider{{
		Name: "corp", GrantType: MCPGrantJWTBearer, Delegation: true, Actor: &MCPActorToken{Source: MCPActorSourceHeader, HeaderName: "X-Actor-Token"},
	}}}
	m.SetUpstreamIdentity(in)
	assert.Equal(t, in, m.UpstreamIdentity())
	assert.Equal(t, in, m.ToResponse(false).UpstreamIdentity)
	m.SetUpstreamIdentity(nil)
	assert.Empty(t, m.UpstreamIdentityJSON)

	// Without a mode there is nothing to show: stored as none, read as nil.
	m.SetUpstreamIdentity(&MCPUpstreamIdentity{})
	assert.Empty(t, m.UpstreamIdentityJSON)
	for _, raw := range []string{"null", "{}", `{"mode":""}`} {
		m.UpstreamIdentityJSON = raw
		assert.Nil(t, m.UpstreamIdentity(), raw)
		assert.Nil(t, m.ToResponse(false).UpstreamIdentity, raw)
	}
}
