package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
)

// TAS-120 (znqr.24): the on-behalf-of hint, contract rule R9.
func TestApplyOnBehalfOfHint(t *testing.T) {
	alice := &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}
	plugin := &authidentity.Principal{ID: "from-plugin", Verification: authidentity.VerificationDeclared}
	const asserted, declared, verified = authidentity.VerificationAsserted, authidentity.VerificationDeclared, authidentity.VerificationVerified
	agent := func(pattern string, subject *authidentity.Principal) AuthIdentity {
		id := AuthIdentity{AgentMayAssertSubject: true, AgentSubjectPattern: pattern}
		id.AgentID, id.Subject = "7", subject
		return id
	}
	other := func(subject *authidentity.Principal) AuthIdentity {
		id := AuthIdentity{AgentSubjectPattern: "*@acme.com"} // the switch decides, not the pattern
		id.AgentID, id.Subject = "7", subject
		return id
	}
	for name, tc := range map[string]struct {
		id    AuthIdentity
		hints []string
		// permitted: no refusal and no report in either mode.
		permitted bool
		subject   string // after the request was served
		how       authidentity.Verification
		fromHint  bool
	}{
		"no hint":                            {agent("", nil), nil, true, "", "", false},
		"a blank hint":                       {other(nil), []string{" "}, true, "", "", false},
		"permitted, any value":               {agent("", nil), []string{"bob"}, true, "bob", asserted, true},
		"permitted by pattern":               {agent("*@acme.com", nil), []string{"BOB@Acme.com"}, true, "BOB@Acme.com", asserted, true},
		"permitted, replaces a declared one": {agent("", plugin), []string{"bob"}, true, "bob", asserted, true},
		"permitted, never a verified one":    {agent("", alice), []string{"bob"}, true, "alice", verified, false},
		"outside the pattern":                {agent("*@acme.com", nil), []string{"bob@evil.example"}, false, "bob@evil.example", declared, true},
		"repeated":                           {agent("", nil), []string{"bob", "eve"}, false, "", "", false},
		"control character":                  {agent("", nil), []string{"bob\x01"}, false, "", "", false},
		"not permitted":                      {other(nil), []string{"bob@acme.com"}, false, "bob@acme.com", declared, true},
		"not permitted, verified subject":    {other(alice), []string{"bob@acme.com"}, false, "alice", verified, false},
		"not permitted, a plugin's subject":  {other(plugin), []string{"bob@acme.com"}, false, "from-plugin", declared, false},
	} {
		for _, mode := range []authidentity.HintMode{authidentity.HintIgnore, authidentity.HintReject, ""} {
			t.Run(name+"/"+string(mode), func(t *testing.T) {
				var got []identityaudit.Denial
				cv := requirementsValidator()
				cv.authHooks = &AuthHooks{OnBehalfOfHint: mode, IdentityDenied: func(d identityaudit.Denial) { got = append(got, d) }}
				id := tc.id
				before := id
				r := httptest.NewRequest(http.MethodPost, "/llm/call/open", nil)
				for _, h := range tc.hints {
					r.Header.Add("X-Tyk-User-Id", h)
				}
				r = r.WithContext(WithAuthIdentity(r.Context(), &id))
				w := httptest.NewRecorder()
				r, refused := cv.applyOnBehalfOfHint(w, r)

				assert.Zero(t, id.UserID, "never resolved to a user")
				assert.False(t, id.Delegated)
				if mode != "" {
					_, again := cv.applyOnBehalfOfHint(httptest.NewRecorder(), r)
					assert.False(t, again, "once per request")
				}
				if mode == "" { // Studio's own gateway
					assert.False(t, refused)
					assert.Equal(t, before, id)
					assert.Empty(t, got)
					return
				}
				if !tc.permitted && mode == authidentity.HintReject {
					require.True(t, refused)
					assert.Equal(t, http.StatusForbidden, w.Code)
					assert.Equal(t, authidentity.ErrOnBehalfOfNotPermitted, refusalCode(t, w))
					assert.Equal(t, before, id, "a refused request keeps its identity")
				} else {
					require.False(t, refused)
					assert.Equal(t, tc.subject, id.OnBehalfOf())
					if tc.subject != "" {
						assert.Equal(t, tc.how, id.Subject.Verification)
					}
					assert.Equal(t, tc.fromHint, id.SubjectFromHint)
					assert.Equal(t, tc.how == asserted, id.SubjectAsserted())
				}
				if tc.permitted {
					assert.Empty(t, got)
					return
				}
				require.Len(t, got, 1, "audited in both modes")
				assert.Equal(t, mode == authidentity.HintIgnore, got[0].Ignored)
				assert.Equal(t, authidentity.ErrOnBehalfOfNotPermitted, got[0].Code)
				assert.Equal(t, tc.subject, got[0].SubjectID)
				assert.Equal(t, tc.how, got[0].SubjectVerification)
			})
		}
	}
}

// The inner hop of the loopback keeps what the outer hop decided, and does
// not see the hint as its own.
func TestOnBehalfOfHint_InnerHop(t *testing.T) {
	p := &Proxy{failoverToken: newFailoverToken()}
	id := &AuthIdentity{SubjectFromHint: true}
	id.AppID = 9
	id.Subject = &authidentity.Principal{ID: "bob", Verification: authidentity.VerificationDeclared}
	h := http.Header{}
	require.True(t, authHandoffHeaders(WithAuthIdentity(context.Background(), id), h))
	r := httptest.NewRequest(http.MethodPost, "/llm/call/open", nil)
	r.Header = h
	_, ok := p.parseAuthHandoff(r)
	assert.False(t, ok, "a client cannot send it")
	r.Header.Set(hdrFailoverToken, p.failoverToken)
	got, ok := p.parseAuthHandoff(r)
	require.True(t, ok)
	assert.True(t, got.SubjectFromHint)
	assert.Equal(t, "bob", got.OnBehalfOf())
	stripAuthHandoffHeaders(r.Header)
	assert.Empty(t, r.Header.Get(hdrAuthHandoffHint))

	cv := requirementsValidator()
	cv.authHooks = &AuthHooks{OnBehalfOfHint: authidentity.HintReject, IdentityDenied: func(identityaudit.Denial) { t.Error("reported again") }}
	cv.p.failoverToken = p.failoverToken
	cv.service = &appService{apps: map[uint]*models.App{9: {ID: 9, IsActive: true, LLMs: []models.LLM{{Name: "open", Active: true}}}}}
	require.True(t, authHandoffHeaders(WithAuthIdentity(context.Background(), id), r.Header))
	r.Header.Set(hdrInternalHop, internalHopToken)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Header.Set("X-Tyk-User-Id", "eve")
	served := false
	w := httptest.NewRecorder()
	require.True(t, cv.handoffAuth(w, r, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		_, refused := cv.applyOnBehalfOfHint(w, r)
		assert.False(t, refused)
		assert.Equal(t, "bob", AuthIdentityFromContext(r.Context()).OnBehalfOf())
	})))
	assert.True(t, served, w.Body.String())
}

// The hint is dealt with before the post-auth plugins: they see its subject,
// and a refused request never reaches them. What they do to the header
// afterwards changes nothing.
func TestOnBehalfOfHint_BeforePostAuthPlugins(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     authidentity.HintMode
		may      bool
		verified bool
		subject  string
		how      authidentity.Verification
		denials  int
		refused  bool
	}{
		{"permitted", authidentity.HintReject, true, false, "bob", authidentity.VerificationAsserted, 0, false},
		{"ignored", authidentity.HintIgnore, false, false, "bob", authidentity.VerificationDeclared, 1, false},
		{"permitted, verified subject", authidentity.HintIgnore, true, true, "alice", authidentity.VerificationVerified, 0, false},
		{"ignored, verified subject", authidentity.HintIgnore, false, true, "alice", authidentity.VerificationVerified, 1, false},
		{"rejected", authidentity.HintReject, false, false, "", "", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			denials, hooked := 0, 0
			check := func(id *AuthIdentity) {
				t.Helper()
				require.NotNil(t, id.Subject)
				assert.Equal(t, tc.subject, id.Subject.ID)
				assert.Equal(t, tc.how, id.Subject.Verification)
				assert.Zero(t, id.UserID, "never resolved to a user")
				assert.Equal(t, tc.subject == "bob", id.SubjectFromHint)
				if tc.how == authidentity.VerificationDeclared {
					assert.Empty(t, vendorEndUserInput(id), "an ignored hint is not the vendor's end user")
				}
			}
			cv := requirementsValidator()
			cv.authHooks = &AuthHooks{OnBehalfOfHint: tc.mode,
				IdentityDenied: func(identityaudit.Denial) { denials++ },
				ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
					id.AgentID, id.AgentMayAssertSubject = "7", tc.may
					return nil
				},
				PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
					hooked++
					check(AuthIdentityFromContext(r.Context()))
					r.Header.Set("X-Tyk-User-Id", "eve")
					return false
				}}
			id := &AuthIdentity{}
			id.AppID = 7
			if tc.verified {
				id.Subject = &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}
			}
			r := httptest.NewRequest(http.MethodPost, "/llm/call/open", nil)
			r.Header.Set("X-Tyk-User-Id", "bob")
			w := httptest.NewRecorder()
			r, blocked := cv.postAuth(w, r.WithContext(WithAuthIdentity(r.Context(), id)), 7)
			assert.Equal(t, tc.refused, blocked)
			if tc.refused {
				assert.Zero(t, hooked, "no plugin sees it")
				assert.Equal(t, http.StatusForbidden, w.Code)
				assert.Equal(t, 1, denials)
				return
			}
			assert.Equal(t, 1, hooked)
			// Middleware, after the plugins.
			require.False(t, cv.resolveAgent(w, r))
			r, refused := cv.applyOnBehalfOfHint(w, r)
			assert.False(t, refused)
			check(AuthIdentityFromContext(r.Context()))
			assert.Equal(t, tc.denials, denials)
		})
	}
}

// An ignored hint never chooses the vendor's end-user value; an asserted
// subject is the agent's to name. Neither is the request's user for plugins.
func TestOnBehalfOfHint_VendorEndUserAndPlugins(t *testing.T) {
	id := &AuthIdentity{SubjectFromHint: true}
	id.Subject = &authidentity.Principal{ID: "bob", Verification: authidentity.VerificationDeclared}
	assert.Empty(t, vendorEndUserInput(id))
	assert.Empty(t, id.VouchedSubject())
	id.Actor = &authidentity.Principal{ID: "bot"}
	assert.Equal(t, "actor\x00|bot", vendorEndUserInput(id), "as without the hint")
	id.Subject.Verification = authidentity.VerificationAsserted
	assert.Equal(t, "asserted\x00|bob", vendorEndUserInput(id))
	assert.Empty(t, id.VouchedSubject())
	id.SubjectFromHint, id.Subject.Verification = false, authidentity.VerificationDeclared
	assert.Equal(t, "|bob", vendorEndUserInput(id), "an auth plugin's subject counts")
	assert.Equal(t, "bob", id.VouchedSubject())
}

// The user an auth plugin named stays what the request belongs to
// (VouchedSubject) next to a permitted hint: before the post-auth plugins,
// after them, and on the inner hop of the loopback, where the plugins of an
// /ai/ request run.
func TestOnBehalfOfHint_KeepsTheAuthPluginsUser(t *testing.T) {
	for _, user := range []string{"alice", "", "Zo\u00eb \"x\""} {
		t.Run(user, func(t *testing.T) {
			hooked := 0
			check := func(id *AuthIdentity) {
				t.Helper()
				assert.Equal(t, user, id.VouchedSubject())
				assert.Equal(t, "bob", id.OnBehalfOf())
				assert.True(t, id.SubjectAsserted())
				assert.Zero(t, id.UserID)
			}
			cv := requirementsValidator()
			cv.p.failoverToken = newFailoverToken()
			cv.service = &appService{apps: map[uint]*models.App{7: {ID: 7, IsActive: true, LLMs: []models.LLM{{Name: "open", Active: true}}}}}
			cv.authHooks = &AuthHooks{OnBehalfOfHint: authidentity.HintReject,
				ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
					id.AgentID, id.AgentMayAssertSubject = "7", true
					return nil
				},
				PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
					hooked++
					check(AuthIdentityFromContext(r.Context()))
					return false
				}}
			r := httptest.NewRequest(http.MethodPost, "/llm/call/open", nil)
			r.Header.Set("X-Tyk-User-Id", "bob")
			id := pluginIdentity(7, AuthResult{Outcome: AuthAccepted, AppID: 7, Subject: user}, true)
			r, blocked := cv.postAuth(httptest.NewRecorder(), r.WithContext(WithAuthIdentity(r.Context(), id)), 7)
			require.False(t, blocked)
			check(AuthIdentityFromContext(r.Context()))

			inner := httptest.NewRequest(http.MethodPost, "/llm/call/open", nil)
			require.True(t, authHandoffHeaders(r.Context(), inner.Header))
			inner.Header.Set(hdrFailoverToken, cv.p.failoverToken)
			inner.Header.Set(hdrInternalHop, internalHopToken)
			inner.RemoteAddr = "127.0.0.1:40000"
			w, served := httptest.NewRecorder(), false
			require.True(t, cv.handoffAuth(w, inner, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				served = true
				check(AuthIdentityFromContext(r.Context()))
			})))
			assert.True(t, served, w.Body.String())
			assert.Equal(t, 2, hooked, "on both hops")
		})
	}
}

// A tool request runs no post-auth plugin; its hint is dealt with all the
// same.
func TestOnBehalfOfHint_ToolRoute(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)
	f := newOAuthACLFixture(t, db)
	t.Cleanup(func() { f.proxy.credValidator.SetAuthHooks(nil) })
	for _, tc := range []struct {
		name    string
		mode    authidentity.HintMode
		may     bool
		how     authidentity.Verification
		refused bool
	}{
		{"not permitted, reject", authidentity.HintReject, false, "", true},
		{"not permitted, ignore", authidentity.HintIgnore, false, authidentity.VerificationDeclared, false},
		{"permitted", authidentity.HintReject, true, authidentity.VerificationAsserted, false},
	} {
		for form, credential := range map[string]string{"Bearer": "Bearer " + f.appA.Credential.Secret, "plain": f.appA.Credential.Secret} {
			t.Run(tc.name+"/"+form, func(t *testing.T) {
				var denied []identityaudit.Denial
				f.proxy.credValidator.SetAuthHooks(&AuthHooks{OnBehalfOfHint: tc.mode,
					IdentityDenied: func(d identityaudit.Denial) { denied = append(denied, d) },
					ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
						id.AgentID, id.AgentMayAssertSubject = strconv.FormatUint(uint64(id.AppID), 10), tc.may
						return nil
					}})
				var got *AuthIdentity
				r := mcpRequest(t, f.toolA.Slug, "", initializePayloadForTest())
				r.Header.Set("Authorization", credential)
				r.Header.Set("X-Tyk-User-Id", "bob")
				w := httptest.NewRecorder()
				f.proxy.credValidator.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					got = AuthIdentityFromContext(r.Context())
				})).ServeHTTP(w, r)
				if !tc.may {
					require.Len(t, denied, 1)
					assert.Equal(t, AuthTargetTool, denied[0].ResourceType)
					assert.Equal(t, !tc.refused, denied[0].Ignored)
				} else {
					assert.Empty(t, denied)
				}
				if tc.refused {
					assert.Nil(t, got)
					assert.Equal(t, http.StatusForbidden, w.Code)
					assert.Contains(t, w.Body.String(), authidentity.ErrOnBehalfOfNotPermitted)
					return
				}
				require.NotNil(t, got, w.Body.String())
				assert.Equal(t, "bob", got.OnBehalfOf())
				assert.Equal(t, tc.how, got.Subject.Verification)
				assert.Zero(t, got.UserID)
			})
		}
	}
}
