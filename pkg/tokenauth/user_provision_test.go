package tokenauth

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// R12: only a verified subject that is not the client id may be a user.
func TestUserSubject(t *testing.T) {
	verified := func(id string) *authidentity.IdentityContext {
		return &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: id, Verification: authidentity.VerificationVerified}}
	}
	s, ok := UserSubject(verified("alice"), "cli")
	assert.True(t, ok)
	assert.Equal(t, "alice", s)
	for name, tc := range map[string]struct {
		id     *authidentity.IdentityContext
		client string
	}{
		"no context":    {nil, "cli"},
		"no subject":    {&authidentity.IdentityContext{}, "cli"},
		"the client id": {verified("cli"), "cli"},
		"asserted":      {&authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationAsserted}}, "cli"},
		"empty id":      {verified(""), "cli"},
	} {
		_, ok := UserSubject(tc.id, tc.client)
		assert.False(t, ok, name)
	}
}

func TestClaimTexts(t *testing.T) {
	claims := map[string]any{
		"email":      "a@example.test",
		"realm.role": "flat",
		"realm":      map[string]any{"groups": []any{"eng", 3, "ops"}, "one": "solo"},
		"list":       []string{"x"},
	}
	assert.Equal(t, "a@example.test", ClaimText(claims, "email"))
	assert.Equal(t, "flat", ClaimText(claims, "realm.role"), "a key with a dot wins")
	assert.Equal(t, "", ClaimText(claims, "realm"), "not a string")
	assert.Equal(t, "", ClaimText(claims, ""))
	assert.Equal(t, "", ClaimText(nil, "email"))
	assert.Equal(t, []string{"eng", "ops"}, ClaimTexts(claims, "realm.groups"))
	assert.Equal(t, []string{"solo"}, ClaimTexts(claims, "realm.one"))
	assert.Equal(t, []string{"x"}, ClaimTexts(claims, "list"))
	assert.Nil(t, ClaimTexts(claims, "missing.path"))
}
