package oauthcimd

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKeepPublishedKeys(t *testing.T) {
	const a = `{"kty":"EC","crv":"P-256","kid":"a","x":"ax","y":"ay"}`
	const b = `{"kty":"RSA","kid":"b","n":"bn","e":"AQAB"}`
	set := func(keys string) json.RawMessage { return json.RawMessage(`{"keys":[` + keys + `]}`) }

	for name, tc := range map[string]struct {
		published json.RawMessage
		want      json.RawMessage
		removed   int
	}{
		"unchanged":                {set(a + "," + b), set(a + "," + b), 0},
		"other order":              {set(b + "," + a), set(a + "," + b), 0},
		"one removed":              {set(b), set(b), 1},
		"a new key is not added":   {set(b + `,{"kty":"EC","crv":"P-256","kid":"c","x":"cx","y":"cy"}`), set(b), 1},
		"same kid, another key":    {set(b + `,{"kty":"EC","crv":"P-256","kid":"a","x":"zz","y":"ay"}`), set(b), 1},
		"same key, other members":  {set(b + `,{"y":"ay","x":"ax","crv":"P-256","kty":"EC","kid":"a2","use":"sig"}`), set(a + "," + b), 0},
		"members in capitals":      {set(b + `,{"KTY":"EC","Crv":"P-256","kid":"a","X":"ax","Y":"ay"}`), set(a + "," + b), 0},
		"no keys left":             {set(""), set(""), 2},
		"the document has no jwks": {nil, set(""), 2},
	} {
		t.Run(name, func(t *testing.T) {
			got, removed, err := KeepPublishedKeys(set(a+","+b), tc.published)
			require.NoError(t, err)
			require.JSONEq(t, string(tc.want), string(got))
			require.Equal(t, tc.removed, removed)
		})
	}
	capitals := func(x string) string { return `{"kty":"EC","crv":"P-256","X":"` + x + `","Y":"y"}` }
	got, removed, err := KeepPublishedKeys(set(capitals("one")+","+capitals("two")), set(capitals("two")))
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	require.JSONEq(t, string(set(capitals("two"))), string(got))

	for _, bad := range []string{`[]`, `{"keys":["x"]}`, `{"keys":[{"kty":"EC","x":1}]}`, `{`} {
		_, _, err := KeepPublishedKeys(set(a), json.RawMessage(bad))
		require.ErrorIs(t, err, ErrInvalidDocument, bad)
	}
}
