package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/toolrules"
)

const (
	rulesBundlePath = "/x/codex/tool-rules/bundle"
	decisionsPath   = "/x/codex/tool-rules/decisions"
)

func newToolRulesFixture(t *testing.T) *settingsFixture {
	t.Helper()
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	f := newSettingsFixture(t)
	require.NoError(t, f.db.AutoMigrate(&models.ComplianceEvent{})) // analytics.Migrate
	return f
}

func (f *settingsFixture) publishRule(t *testing.T, pack, rule string) {
	t.Helper()
	if _, err := f.packs.Get(pack); err != nil {
		_, err = f.packs.Create(pack, pack, "")
		require.NoError(t, err)
	}
	_, err := f.packs.Publish(pack, []byte(`{"schema_version":1,"tool_rules":{"rules":[{"id":"r","rule":"`+rule+`","outcome":"deny"}]}}`), f.user.ID)
	require.NoError(t, err)
}

func (f *settingsFixture) upload(token, body string) *httptest.ResponseRecorder {
	return performOAuthRequest(f.router, "POST", decisionsPath, body, map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"})
}

func (f *settingsFixture) bundle(t *testing.T, w *httptest.ResponseRecorder) *toolrule.Bundle {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	keys, err := toolrules.Keys(f.db)
	require.NoError(t, err)
	b, err := toolrule.Verify(w.Body.Bytes(), keys.Public, time.Now())
	require.NoError(t, err)
	return b
}

func decisionBody(id string) string {
	return fmt.Sprintf(`{"id":%q,"decided_at":%q,"session_id":"s","tool_kind":"shell","outcome":"deny","mode":"enforce","pack_id":"p","pack_version":"1","rule_id":"r"}`,
		id, time.Now().UTC().Format(time.RFC3339Nano))
}

func TestToolRules_Token(t *testing.T) {
	testManagedSettingsToken(t, models.AgentTypeCodex, rulesBundlePath, http.StatusOK)

	f := newToolRulesFixture(t)
	for _, token := range []string{"", "nope", f.signIn(t, models.AgentTypeClaudeCode, nil, time.Hour), f.signIn(t, models.AgentTypeCodex, nil, -time.Minute)} {
		assert.Equal(t, http.StatusUnauthorized, f.upload(token, `{"decisions":[]}`).Code)
	}
	project, _ := f.joinProject(t, "alpha")
	member := f.signIn(t, models.AgentTypeCodex, &project, time.Hour)
	require.Equal(t, http.StatusOK, f.upload(member, `{"decisions":[]}`).Code)
	require.NoError(t, f.db.Exec("DELETE FROM project_members WHERE project_id = ?", project).Error)
	assert.Equal(t, http.StatusUnauthorized, f.upload(member, `{"decisions":[]}`).Code)
	disabled := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	require.NoError(t, f.db.Model(&models.User{}).Where("id = ?", f.user.ID).Update("disabled", true).Error)
	assert.Equal(t, http.StatusUnauthorized, f.upload(disabled, `{"decisions":[]}`).Code)
}

func TestToolRulesBundle(t *testing.T) {
	f := newToolRulesFixture(t)
	project, _ := f.joinProject(t, "alpha")
	outside, inside := f.signIn(t, models.AgentTypeCodex, nil, time.Hour), f.signIn(t, models.AgentTypeCodex, &project, time.Hour)
	assert.Empty(t, f.bundle(t, f.get(rulesBundlePath, outside, "")).PackID, "none is assigned")

	f.publishRule(t, "general", "shell:general *")
	f.publishRule(t, "special", "shell:special *")
	f.assignTo(t, models.AgentTypeCodex, nil, "general")
	f.assignTo(t, models.AgentTypeCodex, &project, "special")
	w := f.get(rulesBundlePath, outside, "")
	assert.Equal(t, "shell:general *", f.bundle(t, w).Rules[0].Rule)
	assert.Equal(t, "shell:special *", f.bundle(t, f.get(rulesBundlePath, inside, "")).Rules[0].Rule)
	assert.Equal(t, "private, no-cache", w.Header().Get("Cache-Control"))

	etag := w.Header().Get("ETag")
	assert.Equal(t, http.StatusNotModified, f.get(rulesBundlePath, outside, etag).Code)
	f.publishRule(t, "general", "shell:changed *")
	assert.Equal(t, "shell:changed *", f.bundle(t, f.get(rulesBundlePath, outside, etag)).Rules[0].Rule)
}

// A user who joins a team gets the team's rules, also with the ETag of the
// rules from before.
func TestToolRulesBundle_Team(t *testing.T) {
	f := newToolRulesFixture(t)
	f.publishRule(t, "general", "shell:general *")
	f.publishRule(t, "team", "shell:team *")
	f.assignTo(t, models.AgentTypeCodex, nil, "general")
	team := models.Group{Name: "a"}
	require.NoError(t, f.db.Create(&team).Error)
	_, err := f.packs.AssignTeam(services.TeamPolicyInput{AgentType: models.AgentTypeCodex, GroupID: team.ID, PackID: "team"})
	require.NoError(t, err)
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	w := f.get(rulesBundlePath, token, "")
	assert.Equal(t, "shell:general *", f.bundle(t, w).Rules[0].Rule)
	require.NoError(t, f.db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", f.user.ID, team.ID).Error)
	assert.Equal(t, "shell:team *", f.bundle(t, f.get(rulesBundlePath, token, w.Header().Get("ETag"))).Rules[0].Rule)
}

// "No rules" and "the rules cannot be read" are never the same answer, and a
// known agent type never gets a 404.
func TestToolRulesBundle_FailsClosed(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, f *settingsFixture){
		"the version is not a policy": func(t *testing.T, f *settingsFixture) {
			require.NoError(t, f.db.Exec("UPDATE policy_pack_versions SET content = '{}'").Error)
		},
		"the pack does not exist": func(t *testing.T, f *settingsFixture) {
			require.NoError(t, f.db.Model(&models.AgentPolicyAssignment{}).Where("1 = 1").Update("pack_id", "gone").Error)
		},
		"no keys":        dropTable("policy_signing_keys"),
		"no assignments": dropTable("agent_policy_assignments"),
		"no users":       dropTable("users"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newToolRulesFixture(t)
			token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
			f.publishRule(t, "p", "shell:x")
			f.assignTo(t, models.AgentTypeCodex, nil, "p")
			breakIt(t, f)
			w := f.get(rulesBundlePath, token, "")
			assert.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), `"error":`)
		})
	}
	f := newToolRulesFixture(t)
	for _, agentType := range models.SignInAgentTypes {
		w := f.get(signInPath(agentType, "/tool-rules/bundle"), f.signIn(t, agentType, nil, time.Hour), "")
		assert.Equal(t, agentType, f.bundle(t, w).AgentType)
	}
}

func TestToolDecisions(t *testing.T) {
	f := newToolRulesFixture(t)
	project, _ := f.joinProject(t, "alpha")
	token := f.signIn(t, models.AgentTypeCodex, &project, time.Hour)
	one := decisionBody("0123456789abcdef")
	// What the token says counts, and content has no place to go.
	body := `{"user_id":999,"decisions":[` + strings.Replace(one, "{", `{"user_id":999,"project_id":999,"agent_type":"opencode","command":"cat secret","path":"/secret",`, 1) + `,null]}`
	w := f.upload(token, body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"stored":1,"not_kept":0,"refused":1}`, w.Body.String())
	w = f.upload(token, body)
	assert.JSONEq(t, `{"stored":0,"not_kept":0,"refused":1}`, w.Body.String(), "sent twice")

	var rows []models.ToolDecision
	require.NoError(t, f.db.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, f.user.ID, rows[0].UserID)
	assert.Equal(t, project, *rows[0].ProjectID)
	assert.Equal(t, f.appID, rows[0].AppID)
	assert.Equal(t, models.AgentTypeCodex, rows[0].AgentType)
	var events []models.ComplianceEvent
	require.NoError(t, f.db.Find(&events).Error)
	require.Len(t, events, 1)
	stored, err := json.Marshal([]any{rows, events})
	require.NoError(t, err)
	assert.NotContains(t, string(stored), "secret")

	for _, bad := range []string{"", "nope", "[]", `{"decisions":{}}`, `{}`} {
		assert.Equal(t, http.StatusBadRequest, f.upload(token, bad).Code, bad)
	}
	many := strings.TrimSuffix(strings.Repeat("null,", toolrules.MaxBatch+1), ",")
	assert.Equal(t, http.StatusRequestEntityTooLarge, f.upload(token, `{"decisions":[`+many+`]}`).Code)
	assert.Equal(t, http.StatusRequestEntityTooLarge, f.upload(token, `{"x":"`+strings.Repeat("a", maxDecisionsBody)+`"}`).Code)

	require.NoError(t, f.db.Exec("DROP TABLE tool_decisions").Error)
	assert.Equal(t, http.StatusServiceUnavailable, f.upload(token, `{"decisions":[`+one+`]}`).Code, "the client keeps them")
}

// The ids of the call and its turn are optional: whatever a client sends as one,
// its batch is stored.
func TestToolDecisions_CallIDs(t *testing.T) {
	f := newToolRulesFixture(t)
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	const turn = "0199c0de-1111-7222-8333-abcdefabcdef"
	var decisions []string
	for i, ids := range []string{
		``, // an older tyk-ai
		`"tool_call_id":"call_1","turn_id":"` + turn + `",`,
		`"tool_call_id":5,"turn_id":{"id":"x"},`,
		`"tool_call_id":"` + strings.Repeat("a", 2000) + `","turn_id":"turn 1",`,
	} {
		decisions = append(decisions, strings.Replace(decisionBody(fmt.Sprintf("%d-00000000000000", i)), "{", "{"+ids, 1))
	}
	w := f.upload(token, `{"decisions":[`+strings.Join(decisions, ",")+`]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"stored":4,"not_kept":0,"refused":0}`, w.Body.String())
	var rows []models.ToolDecision
	require.NoError(t, f.db.Order("decision_id").Find(&rows).Error)
	require.Len(t, rows, 4)
	for i, want := range [][2]string{{}, {"call_1", turn}, {}, {}} {
		assert.Equal(t, want, [2]string{rows[i].ToolCallID, rows[i].TurnID}, i)
	}
}

// The policy status shows which rules a client has, and when it last sent
// decisions.
func TestToolRules_PolicyStatus(t *testing.T) {
	f := newToolRulesFixture(t)
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	require.NoError(t, f.db.Model(&models.AccessToken{}).Where("1 = 1").Update("family_id", "family").Error)
	client := func() (c models.PolicyClient) {
		t.Helper()
		require.NoError(t, f.db.Take(&c, "family_id = ?", "family").Error)
		return c
	}
	now := time.Now()
	require.NoError(t, models.SavePolicyClientToken(f.db, models.PolicyClient{FamilyID: "family", UserID: f.user.ID, AgentType: models.AgentTypeCodex, TokenIssuedAt: now, ExpiresAt: now.Add(time.Hour)}))
	assert.Nil(t, client().BundleVersion)
	f.publishRule(t, "p", "shell:x")
	f.assignTo(t, models.AgentTypeCodex, nil, "p")
	require.Equal(t, http.StatusOK, f.get(rulesBundlePath, token, "").Code)
	require.NotNil(t, client().BundleVersion)
	assert.Equal(t, "1", *client().BundleVersion)
	assert.Nil(t, client().LastUploadAt)
	require.Equal(t, http.StatusOK, f.upload(token, `{"decisions":[]}`).Code)
	require.NotNil(t, client().LastUploadAt)
	assert.WithinDuration(t, now, *client().LastUploadAt, time.Minute)
}

// A client whose sign-in has no app gets rid of its decisions too.
func TestToolDecisions_NoApp(t *testing.T) {
	f := newToolRulesFixture(t)
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	require.NoError(t, f.db.Exec("UPDATE access_tokens SET app_id = NULL").Error)
	w := f.upload(token, `{"decisions":[`+decisionBody("no-app-000000000000")+`]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var d models.ToolDecision
	require.NoError(t, f.db.First(&d).Error)
	assert.Equal(t, []uint{0, f.user.ID}, []uint{d.AppID, d.UserID})
}

func TestToolDecisions_TooOften(t *testing.T) {
	f := newToolRulesFixture(t)
	f.api.uploads = newUploadLimiter()
	now := time.Now()
	f.api.uploads.now = func() time.Time { return now }
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	for range uploadRequests.max {
		require.Equal(t, http.StatusOK, f.upload(token, `{"decisions":[]}`).Code)
	}
	w := f.upload(token, `{"decisions":[]}`)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1", w.Header().Get("Retry-After"))
	now = now.Add(time.Second)
	assert.Equal(t, http.StatusOK, f.upload(token, `{"decisions":[]}`).Code)
	assert.Equal(t, http.StatusOK, f.get(rulesBundlePath, token, "").Code, "the rules have a limit of their own")
}

// The limit is on decisions. What is over it is refused as a whole, so that the
// client can send it again, and an administrator sees it once.
func TestToolDecisions_TooMany(t *testing.T) {
	f := newToolRulesFixture(t)
	now := time.Now()
	f.api.uploads = newUploadLimiter()
	f.api.uploads.now = func() time.Time { return now }
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	sent := 0
	batch := func(n int) string {
		var all []string
		for range n {
			sent++
			all = append(all, decisionBody(fmt.Sprintf("decision-%012d", sent)))
		}
		return `{"decisions":[` + strings.Join(all, ",") + `]}`
	}
	stored := func() (n int64) {
		require.NoError(t, f.db.Model(&models.ToolDecision{}).Count(&n).Error)
		return n
	}
	for range uploadDecisions.max / toolrules.MaxBatch {
		require.Equal(t, http.StatusOK, f.upload(token, batch(toolrules.MaxBatch)).Code)
	}
	require.EqualValues(t, uploadDecisions.max, stored())

	refused := batch(toolrules.MaxBatch)
	var wait time.Duration
	for range 3 {
		w := f.upload(token, refused)
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		assert.Contains(t, w.Body.String(), "None of this upload was stored")
		seconds, err := strconv.Atoi(w.Header().Get("Retry-After"))
		require.NoError(t, err)
		wait = time.Duration(seconds) * time.Second
	}
	assert.EqualValues(t, uploadDecisions.max, stored(), "nothing of it")
	assert.Equal(t, http.StatusOK, f.upload(token, `{"decisions":[]}`).Code, "nothing to count")
	var limited int64
	require.NoError(t, f.db.Model(&models.ComplianceEvent{}).Where("event_type = ?", toolrules.EventLimited).Count(&limited).Error)
	assert.EqualValues(t, 1, limited)

	// The time in the answer is long enough, and what was refused did not count.
	now = now.Add(wait)
	assert.Equal(t, http.StatusOK, f.upload(token, refused).Code)
	assert.EqualValues(t, uploadDecisions.max+toolrules.MaxBatch, stored())
}

// A client says how many decisions it could not keep, and may say it again.
func TestToolDecisions_Dropped(t *testing.T) {
	f := newToolRulesFixture(t)
	f.api.uploads = newUploadLimiter()
	now := time.Now()
	f.api.uploads.now = func() time.Time { return now }
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	const dropped = `{"decisions":[],"dropped":{"id":"dropped-0000000001","count":12}}`
	require.Equal(t, http.StatusOK, f.upload(token, dropped).Code)
	require.Equal(t, http.StatusOK, f.upload(token, dropped).Code)
	for _, bad := range []string{`{"id":"x","count":1}`, `{"id":"dropped-0000000002","count":0}`, `{"id":"dropped-0000000002","count":-5}`, `{"id":"dropped-0000000002","count":"1"}`, `{}`} {
		assert.Equal(t, http.StatusBadRequest, f.upload(token, `{"decisions":[],"dropped":`+bad+`}`).Code, bad)
	}
	var events []models.ComplianceEvent
	require.NoError(t, f.db.Where("event_type = ?", toolrules.EventLost).Find(&events).Error)
	require.Len(t, events, 1)
	assert.Equal(t, f.user.ID, events[0].UserID)
	assert.Contains(t, events[0].Description, "12 decisions")
	assert.Contains(t, events[0].Description, "reported by the client")

	// It counts for the limit of the user's decisions.
	_, ok := f.api.uploads.take(f.user.ID, uploadDecisions, uploadDecisions.max-2)
	require.True(t, ok)
	assert.Equal(t, http.StatusTooManyRequests, f.upload(token, dropped).Code)
}

// What could not be stored does not count either.
func TestToolDecisions_FailedDoesNotCount(t *testing.T) {
	f := newToolRulesFixture(t)
	f.api.uploads = newUploadLimiter()
	now := time.Now()
	f.api.uploads.now = func() time.Time { return now }
	token := f.signIn(t, models.AgentTypeCodex, nil, time.Hour)
	require.NoError(t, f.db.Exec("ALTER TABLE tool_decisions RENAME TO away").Error)
	require.Equal(t, http.StatusServiceUnavailable, f.upload(token, `{"decisions":[`+decisionBody("decision-0000000001")+`]}`).Code)
	_, ok := f.api.uploads.take(f.user.ID, uploadDecisions, uploadDecisions.max)
	assert.True(t, ok)
}

// An office behind one address, at ten times the average of 10,000 developers
// with 500 calls a day: 579 decisions a second in uploads of 10.
func TestToolDecisions_Office(t *testing.T) {
	f := newToolRulesFixture(t)
	now := time.Now()
	clock := func() time.Time { return now }
	f.api.authThrottle, f.api.uploads = newAuthThrottle(), newUploadLimiter()
	f.api.authThrottle.now, f.api.uploads.now = clock, clock
	var tokens []string
	self := f.user
	for i := range 200 {
		f.user = models.User{Email: fmt.Sprintf("office-%d@example.com", i), Name: "Office"}
		require.NoError(t, f.db.Create(&f.user).Error)
		tokens = append(tokens, f.signIn(t, models.AgentTypeCodex, nil, time.Hour))
	}
	f.user = self
	const uploads = 579 * 60 / 10
	require.Greater(t, uploads, limitDecisionsPerIP.Max, "more than an address had")
	for i := range uploads {
		var all []string
		for j := range 10 {
			all = append(all, strings.Replace(decisionBody(fmt.Sprintf("decision-%d-%08d", j, i)), `"deny"`, `"allow"`, 1))
		}
		require.Equal(t, http.StatusOK, f.upload(tokens[i%len(tokens)], `{"decisions":[`+strings.Join(all, ",")+`]}`).Code, i)
		now = now.Add(time.Minute / uploads)
	}

	// Without a valid token, the address has a limit, which the others do not see.
	for range limitDecisionsPerIP.Max {
		require.Equal(t, http.StatusUnauthorized, f.upload("nope", `{}`).Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, f.upload("nope", `{}`).Code)
	assert.Equal(t, http.StatusOK, f.upload(tokens[0], `{"decisions":[]}`).Code)
}

func TestUploadLimiter(t *testing.T) {
	l := newUploadLimiter()
	start := time.Now()
	now := start
	l.now = func() time.Time { return now }
	rate := uploadRate{60, time.Minute}
	for range 60 {
		_, ok := l.take(1, rate, 1)
		require.True(t, ok)
	}
	for range 100 { // refusals do not make it longer
		wait, ok := l.take(1, rate, 30)
		require.False(t, ok)
		require.Equal(t, 30*time.Second, wait)
	}
	_, ok := l.take(2, rate, 60)
	assert.True(t, ok, "another user")
	now = now.Add(29 * time.Second)
	wait, ok := l.take(1, rate, 30)
	assert.False(t, ok)
	assert.Equal(t, time.Second, wait)
	now = now.Add(time.Second)
	_, ok = l.take(1, rate, 30)
	assert.True(t, ok)
	l.giveBack(1, rate, 10)
	_, ok = l.take(1, rate, 10)
	assert.True(t, ok)
	now = now.Add(2 * time.Minute)
	_, ok = l.take(3, rate, 1)
	assert.True(t, ok)
	assert.Len(t, l.used, 1, "users with nothing in use are forgotten")

	// At the same time, no more than the maximum gets through.
	var through atomic.Int32
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if _, ok := l.take(4, rate, 1); ok {
				through.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 60, through.Load())
	_, ok = (*uploadLimiter)(nil).take(1, rate, 100)
	assert.True(t, ok)
}

// A client that was offline for a day, with five agents that made a call each
// second, gets rid of its queue while they go on.
func TestUploadLimiter_Drains(t *testing.T) {
	l := newUploadLimiter()
	start := time.Now()
	now := start
	l.now = func() time.Time { return now }
	const perSecond = 5
	refused := 0
	left := func(sent int) int { return perSecond*(24*60*60+int(now.Sub(start).Seconds())) - sent }
	sent := 0
	for left(sent) >= toolrules.MaxBatch {
		wait, ok := l.take(1, uploadDecisions, toolrules.MaxBatch)
		if ok {
			sent += toolrules.MaxBatch
			continue
		}
		refused++
		now = now.Add(wait)
		require.Less(t, now.Sub(start), 3*time.Hour, "%d left", left(sent))
	}
	assert.Positive(t, refused)
	assert.Greater(t, sent, perSecond*24*60*60)
	t.Log("drained in", now.Sub(start), "with", refused, "refusals")
}

func TestToolRules_Routes(t *testing.T) {
	withDeviceGrant(t, true)
	a, db := setupTestAPI(t)
	require.NoError(t, models.EnsureSignInClients(db))
	assert.Equal(t, http.StatusUnauthorized, performRequest(a.router, "GET", rulesBundlePath, nil).Code)
	assert.Equal(t, http.StatusUnauthorized, performRequest(a.router, "POST", decisionsPath, map[string]any{}).Code)

	withDeviceGrant(t, false)
	assert.Equal(t, http.StatusPaymentRequired, performRequest(a.router, "GET", rulesBundlePath, nil).Code, "Community Edition")
	assert.Equal(t, http.StatusPaymentRequired, performRequest(a.router, "POST", decisionsPath, map[string]any{}).Code)
}

func TestPolicySigningKeysAPI(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	withDeviceGrant(t, true)
	f := setupLifecycleAPI(t)
	do := func(method, path string, want int) string {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1/policy-signing-keys"+path, nil, f.admin.APIKey)
		require.Equal(t, want, w.Code, w.Body.String())
		assert.NotContains(t, strings.ToLower(w.Body.String()), "private")
		assert.NotContains(t, w.Body.String(), "$ENC")
		return w.Body.String()
	}
	do("GET", "", http.StatusOK)
	var out struct{ Data PolicySigningKeyResponse }
	require.NoError(t, json.Unmarshal([]byte(do("POST", "", http.StatusCreated)), &out))
	assert.False(t, out.Data.Active)
	do("POST", "", http.StatusConflict)
	do("POST", "/nope/activate", http.StatusNotFound)
	require.NoError(t, json.Unmarshal([]byte(do("POST", "/"+out.Data.ID+"/activate", http.StatusOK)), &out))
	assert.True(t, out.Data.Active)
	do("POST", "/"+out.Data.ID+"/activate", http.StatusConflict)

	for _, call := range [][2]string{{"GET", ""}, {"POST", ""}, {"POST", "/" + out.Data.ID + "/activate"}} {
		w := apitest.PerformAuthRequest(f.router, call[0], "/api/v1/policy-signing-keys"+call[1], nil, f.member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%v by a user who is no administrator", call)
	}

	withDeviceGrant(t, false)
	do("GET", "", http.StatusPaymentRequired)
	do("POST", "", http.StatusPaymentRequired)
}
