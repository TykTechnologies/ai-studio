package tokenauth

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsWAG(t *testing.T) {
	jwt := func(header string) string { return base64.RawURLEncoding.EncodeToString([]byte(header)) + ".e30.sig" }
	for _, typ := range []string{"oauth-wag+jwt", "OAuth-WAG+JWT", "application/oauth-wag+jwt", "Application/OAuth-WAG+jwt"} {
		assert.True(t, IsWAG(jwt(`{"alg":"ES256","typ":"`+typ+`"}`)), typ)
	}
	assert.True(t, IsWAG(" "+jwt(`{"typ":"oauth-wag+jwt"}`)))
	for _, other := range []string{"", "wag", "!!.e30.sig", jwt(`{}`), jwt(`not json`), jwt(`{"typ":["oauth-wag+jwt"]}`),
		jwt(`{"typ":"JWT"}`), jwt(`{"typ":"oauth-id-jag+jwt"}`), jwt(`{"typ":"text/oauth-wag+jwt"}`)} {
		assert.False(t, IsWAG(other), other)
	}
}
