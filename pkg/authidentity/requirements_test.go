package authidentity

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequirementsCheck(t *testing.T) {
	verified := func(id string) *Principal { return &Principal{ID: id, Verification: VerificationVerified} }
	key := &IdentityContext{CredentialType: CredentialAPIKey, Actor: verified("agent")}
	jwt := &IdentityContext{CredentialType: CredentialJWT, Actor: verified("svc"), Client: &Client{ID: "svc"}}
	delegated := &IdentityContext{CredentialType: CredentialJWT, Subject: verified("alice"), Actor: verified("bot"), Client: &Client{ID: "ui"}}
	mfa := &IdentityContext{CredentialType: CredentialJWT, Subject: &Principal{ID: "alice", Verification: VerificationVerified, ACR: "mfa"}, Client: &Client{ID: "ui"}}
	nested := &IdentityContext{CredentialType: CredentialJWT, Subject: verified("alice"), Actor: verified("bot"),
		PriorActors: []Principal{{ID: "orchestrator"}, {ID: "root"}}, Client: &Client{ID: "ui"}}
	asserted := &IdentityContext{CredentialType: CredentialAPIKey, Actor: verified("agent")}
	asserted.AssertSubject("bob@acme.com")

	for name, tc := range map[string]struct {
		r    Requirements
		c    *IdentityContext
		want string // the refusal code; "" passes
	}{
		"nothing required, no identity":           {Requirements{}, nil, ""},
		"delegated minimum refuses a key":         {Requirements{MinAssurance: AssuranceDelegated}, key, ErrInsufficientIdentityAssurance},
		"delegated minimum refuses a plain jwt":   {Requirements{MinAssurance: AssuranceDelegated}, jwt, ErrInsufficientIdentityAssurance},
		"delegated minimum accepts delegated":     {Requirements{MinAssurance: AssuranceDelegated}, delegated, ""},
		"jwt minimum accepts delegated":           {Requirements{MinAssurance: AssuranceJWT}, delegated, ""},
		"attested minimum refuses delegated":      {Requirements{MinAssurance: AssuranceAttested}, delegated, ErrInsufficientIdentityAssurance},
		"a minimum refuses no identity":           {Requirements{MinAssurance: AssuranceKey}, nil, ErrInsufficientIdentityAssurance},
		"an unknown minimum is met by nothing":    {Requirements{MinAssurance: "high"}, delegated, ErrInsufficientIdentityAssurance},
		"verified subject: none":                  {Requirements{RequireSubject: RequireSubjectVerified}, jwt, ErrSubjectRequired},
		"verified subject: asserted is not":       {Requirements{RequireSubject: RequireSubjectVerified}, asserted, ErrSubjectRequired},
		"verified subject: present":               {Requirements{RequireSubject: RequireSubjectVerified}, delegated, ""},
		"verified or asserted: asserted":          {Requirements{RequireSubject: RequireSubjectVerifiedOrAsserted}, asserted, ""},
		"verified or asserted: none":              {Requirements{RequireSubject: RequireSubjectVerifiedOrAsserted}, key, ErrSubjectRequired},
		"subject none":                            {Requirements{RequireSubject: RequireSubjectNone}, nil, ""},
		"depth cap on a nested act":               {Requirements{MaxDelegationDepth: 2}, nested, ErrDelegationDepthExceeded},
		"depth at the cap":                        {Requirements{MaxDelegationDepth: 3}, nested, ""},
		"depth 1 within a cap of 1":               {Requirements{MaxDelegationDepth: 1}, delegated, ""},
		"acr met":                                 {Requirements{RequiredACR: []string{"phr", "mfa"}}, mfa, ""},
		"acr missing":                             {Requirements{RequiredACR: []string{"mfa"}}, delegated, ErrInsufficientUserAuthn},
		"acr with no subject":                     {Requirements{RequiredACR: []string{"mfa"}}, jwt, ErrInsufficientUserAuthn},
		"assurance is checked before the subject": {Requirements{MinAssurance: AssuranceDelegated, RequireSubject: RequireSubjectVerified}, key, ErrInsufficientIdentityAssurance},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.r.Check(tc.c)
			if tc.want == "" {
				assert.Nil(t, err)
				return
			}
			require.NotNil(t, err)
			assert.Equal(t, tc.want, err.Code)
		})
	}
}

// The step-up challenge (RFC 9470 section 3): 401 with the error code and
// the accepted acr values.
func TestRequirementsACRChallenge(t *testing.T) {
	err := Requirements{RequiredACR: []string{"phr", "mfa"}}.Check(&IdentityContext{CredentialType: CredentialJWT})
	require.NotNil(t, err)
	assert.Equal(t, 401, err.Status())
	assert.Equal(t, `Bearer error="insufficient_user_authentication", error_description="A different authentication level is required", acr_values="phr mfa"`, err.Challenge())

	assert.Equal(t, `Bearer error="invalid_token"`, NewError(ErrInvalidToken, "x").Challenge())
	assert.Empty(t, NewError(ErrSubjectRequired, "x").Challenge(), "a 403 has no challenge")
}

func TestRequirementsValidateAndZero(t *testing.T) {
	assert.True(t, Requirements{}.IsZero())
	assert.True(t, Requirements{RequireSubject: RequireSubjectNone}.IsZero())
	assert.False(t, Requirements{MaxDelegationDepth: 1}.IsZero())
	assert.False(t, Requirements{RequiredACR: []string{"mfa"}}.IsZero())

	assert.NoError(t, Requirements{MinAssurance: AssuranceDelegated, RequireSubject: RequireSubjectVerified, MaxDelegationDepth: 2, RequiredACR: []string{"mfa"}}.Validate())
	for name, r := range map[string]Requirements{
		"assurance": {MinAssurance: "high"},
		"subject":   {RequireSubject: "sometimes"},
		"depth":     {MaxDelegationDepth: -1},
		"acr":       {RequiredACR: []string{`a"b`}},
	} {
		assert.Error(t, r.Validate(), name)
	}
	assert.Equal(t, []string{"mfa", "phr"}, ParseACRValues("  mfa phr "))
	assert.Nil(t, ParseACRValues(" "))
}

// Requirements are never ignored: with no enforcer registered (a CE
// build), a resource that has any refuses every request; one with none
// passes.
func TestEnforceFailsClosedWithoutEnforcer(t *testing.T) {
	RegisterRequirementsEnforcer(nil)
	t.Cleanup(func() { RegisterRequirementsEnforcer(nil) })
	delegated := &IdentityContext{CredentialType: CredentialJWT, Subject: &Principal{ID: "alice", Verification: VerificationVerified}, Client: &Client{ID: "ui"}}

	assert.Nil(t, Enforce(Requirements{}, nil))
	err := Enforce(Requirements{MinAssurance: AssuranceKey}, delegated)
	require.NotNil(t, err)
	assert.Equal(t, ErrInsufficientIdentityAssurance, err.Code)
	assert.Equal(t, ReasonNoEnforcer, err.Detail)
	err = Enforce(Requirements{MaxDelegationDepth: 5}, delegated)
	require.NotNil(t, err, "any requirement, even one the request meets")

	RegisterRequirementsEnforcer(func(r Requirements, c *IdentityContext) *Error { return r.Check(c) })
	assert.Nil(t, Enforce(Requirements{MinAssurance: AssuranceDelegated}, delegated))
	assert.Equal(t, ErrSubjectRequired, Enforce(Requirements{RequireSubject: RequireSubjectVerified}, &IdentityContext{CredentialType: CredentialAPIKey}).Code)
}

// An acr only counts on a verified subject: one an Agent asserted (or a
// declared one) carrying acr "mfa" is challenged as if it had none, since
// nothing vouches for how that person signed in.
func TestRequiredACRNeedsVerifiedSubject(t *testing.T) {
	r := Requirements{RequiredACR: []string{"mfa"}}
	verified := &IdentityContext{CredentialType: CredentialJWT, Subject: &Principal{ID: "alice", Verification: VerificationVerified, ACR: "mfa"}}
	if e := r.Check(verified); e != nil {
		t.Fatalf("verified subject with acr mfa refused: %v", e)
	}
	for _, v := range []Verification{VerificationAsserted, VerificationDeclared, VerificationNone} {
		c := &IdentityContext{CredentialType: CredentialJWT, Subject: &Principal{ID: "alice", Verification: v, ACR: "mfa"}}
		e := r.Check(c)
		if e == nil || e.Code != ErrInsufficientUserAuthn {
			t.Fatalf("%s subject with acr mfa: got %v, want %s", v, e, ErrInsufficientUserAuthn)
		}
	}
}
