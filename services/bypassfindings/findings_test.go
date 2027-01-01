package bypassfindings

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The passes of the tests run on this morning, and look at the seven days before.
var today = time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)

func day(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }

type world struct {
	*testing.T
	db *gorm.DB
	f  *finder
}

func eachEngine(t *testing.T, test func(w world)) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		test(world{t, db, &finder{db: db, now: func() time.Time { return today }, siteURL: "https://studio.example.com/"}})
	})
}

func (w world) create(row any) {
	w.Helper()
	require.NoError(w, w.db.Create(row).Error)
}

func (w world) user(email string) uint {
	w.Helper()
	u := models.User{Email: email, Name: "Name of " + email}
	w.create(&u)
	return u.ID
}

func (w world) connector(vendor string, made time.Time) {
	w.Helper()
	w.create(&models.VendorConnector{Vendor: vendor, Name: vendor, APIKeyEncrypted: "$ENC/none", CreatedAt: made})
}

// use is that a vendor reports an actor on days.
func (w world) use(vendor, product, kind, actor string, days ...int) {
	w.Helper()
	var c models.VendorConnector
	require.NoError(w, w.db.Where("vendor = ?", vendor).First(&c).Error)
	one := int64(1)
	for _, d := range days {
		w.create(&models.VendorUsageDay{ConnectorID: c.ID, Vendor: vendor, Product: product, Day: day(d), ActorType: kind, Actor: actor, Requests: &one})
	}
}

// signIn is a call with a coding agent's sign-in that has its policy.
func signIn(user uint, agent string, d int) models.LLMChatRecord {
	return models.LLMChatRecord{TimeStamp: day(d).Add(10 * time.Hour), UserID: 999, AnalyticsIdentity: models.AnalyticsIdentity{
		IdentityUserID: &user, SubjectVerification: "verified", AgentTypeID: agent, AgentTypeVersion: "1.0.0", AgentTypeSource: "token", ManagedPolicyVerification: "verified"}}
}

func (w world) call(r models.LLMChatRecord) {
	w.Helper()
	w.create(&r)
}

func (w world) pass(at time.Time) {
	w.Helper()
	w.f.now = func() time.Time { return at }
	require.NoError(w, w.f.pass(w.Context(), func() bool { return true }))
}

// findings are the rows in short: type, vendor, actor, agent type, user, detail,
// status, first and last day of December.
func (w world) findings() (out []string) {
	w.Helper()
	var rows []models.BypassFinding
	require.NoError(w, w.db.Order("type, vendor, actor, agent_type, user_id").Find(&rows).Error)
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s|%s|%s|%s|%d|%s|%s|%d-%d", r.Type, r.Vendor, r.Actor, r.AgentType, r.UserID, r.Detail, r.Status,
			int(r.FirstSeenAt.Sub(day(0)).Hours()/24), int(r.LastSeenAt.Sub(day(0)).Hours()/24)))
	}
	return out
}

func (w world) events() (out []agentgovernance.BypassFindingV1) {
	w.Helper()
	var rows []models.GovernanceOutbox
	require.NoError(w, w.db.Order("created_at, event_id").Find(&rows).Error)
	for _, r := range rows {
		assert.NotContains(w, r.Payload, "@", "ids only")
		var ev agentgovernance.BypassFindingV1
		require.NoError(w, json.Unmarshal([]byte(r.Payload), &ev))
		assert.Equal(w, []any{r.EventID, r.SubjectID, r.Topic}, []any{ev.EventID, ev.FindingID, ev.Topic})
		out = append(out, ev)
	}
	return out
}

func (w world) acknowledge() {
	w.Helper()
	require.NoError(w, w.db.Model(&models.BypassFinding{}).Where("status = ?", models.BypassOpen).
		Updates(map[string]any{"status": models.BypassAcknowledged, "acknowledged_by": 1, "acknowledged_at": today}).Error)
}

func (w world) assign(agent, pack string, at time.Time) {
	w.Helper()
	w.create(&models.AgentPolicyAssignment{AgentType: agent, PackID: pack, PackVersion: "1", CreatedAt: at, UpdatedAt: at})
}

// pack is one with a published version since at, or, without version, one with none.
func (w world) pack(id, version string, at time.Time) {
	w.Helper()
	w.create(&models.PolicyPack{ID: id, Name: id, CurrentVersion: version, CreatedAt: at, UpdatedAt: at})
	if version != "" {
		w.create(&models.PolicyPackVersion{PackID: id, Version: version, Content: "{}", Checksum: "sum", PublishedAt: at})
	}
}

// session is a sign-in whose tokens have had pack since at.
func (w world) session(user uint, agent, pack string, at time.Time) {
	w.Helper()
	w.create(&models.PolicyClient{FamilyID: fmt.Sprintf("%d-%s-%d", user, agent, time.Now().UnixNano()), UserID: user, AgentType: agent, AssignedPackID: pack, AssignedVersion: "1",
		AssignedAt: at, TokenIssuedAt: today, TokenTTLSeconds: 3600, ExpiresAt: today.AddDate(0, 0, 20)})
}

// noPolicy is a sign-in's call without a verified policy.
func noPolicy(user uint, agent string, d int) models.LLMChatRecord {
	r := signIn(user, agent, d)
	r.ManagedPolicyVerification = "none"
	return r
}

// Who uses an agent at its vendor, and has no call with it through the gateway that
// day, has a finding.
func TestNotOnGateway_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		w.connector("openai", day(1))
		w.connector("grok", day(1))
		clean, around, other := w.user("clean@example.com"), w.user("Around@Example.com"), w.user("other@example.com")
		for _, d := range []int{4, 5} {
			w.use("anthropic", "claude_code", models.VendorActorUser, "clean@example.com", d)
			w.call(signIn(clean, "claude-code", d))
		}
		w.use("anthropic", "claude_code", models.VendorActorUser, "around@example.com", 2, 4, 5, 6)
		w.call(signIn(around, "claude-code", 5))
		w.use("anthropic", "claude_code", models.VendorActorUser, "nobody@example.com", 7)
		// A call with another agent doesn't count where the gateway knows the agent,
		// and any call does where it doesn't.
		w.use("anthropic", "claude_code", models.VendorActorUser, "other@example.com", 8)
		w.call(signIn(other, "codex", 8))
		w.use("grok", "grok_build", models.VendorActorUser, "other@example.com", 8, 9)
		w.use("openai", "openai_api", models.VendorActorUser, "other@example.com", 8)
		// So it is with a product that no connector is known to store.
		w.use("openai", "unknown", models.VendorActorUser, "other@example.com", 8, 9)
		// The owner of an App is not who calls.
		w.create(&models.LLMChatRecord{TimeStamp: day(9).Add(time.Hour), UserID: other})
		w.pass(today)
		want := []string{
			fmt.Sprintf("not_on_gateway|anthropic|around@example.com|claude_code|%d||open|4-6", around),
			"not_on_gateway|anthropic|nobody@example.com|claude_code|0||open|7-7",
			fmt.Sprintf("not_on_gateway|anthropic|other@example.com|claude_code|%d||open|8-8", other),
			fmt.Sprintf("not_on_gateway|grok|other@example.com|grok_build|%d||open|9-9", other),
			fmt.Sprintf("not_on_gateway|openai|other@example.com||%d||open|9-9", other),
		}
		assert.Equal(w, want, w.findings())
		events := w.events()
		require.Len(w, events, 5)
		for _, e := range events {
			if e.UserID == around {
				assert.Equal(w, agentgovernance.BypassFindingV1{SchemaVersion: agentgovernance.SchemaVersion, EventID: e.EventID, Topic: agentgovernance.TopicBypassFindingOpened,
					OccurredAt: today, FindingID: e.FindingID, Type: "not_on_gateway", Vendor: "anthropic", AgentType: "claude_code", UserID: around,
					FirstSeenAt: day(4), LastSeenAt: day(6), URL: fmt.Sprintf("https://studio.example.com/admin/bypass-findings?id=%d", e.FindingID)}, e)
			}
		}
		w.pass(today.Add(time.Hour))
		assert.Equal(w, want, w.findings(), "a second pass changes nothing")
		assert.Len(w, w.events(), 5)
	})
}

// The days before a connector was made are what it was made for: nobody was told
// yet to go through the gateway.
func TestNotOnGateway_BeforeConnector_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(6).Add(15*time.Hour))
		w.use("anthropic", "claude_code", models.VendorActorUser, "a@example.com", 4, 5, 6)
		w.pass(today)
		assert.Equal(w, []string{"not_on_gateway|anthropic|a@example.com|claude_code|0||open|6-6"}, w.findings())
	})
}

// A finding about Copilot says which features were used, where GitHub counts no
// amounts. Any call of the user is use of the gateway.
func TestNotOnGateway_CopilotFeatures_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("github_copilot", day(1))
		ada, ben := w.user("ada@example.com"), w.user("ben@example.com")
		w.create(&models.VendorIdentity{Vendor: "github_copilot", Actor: "1", UserID: ada})
		w.create(&models.VendorIdentity{Vendor: "github_copilot", Actor: "2", UserID: ben})
		w.use("github_copilot", "copilot_chat", models.VendorActorUser, "ada-gh#1", 5, 6)
		w.use("github_copilot", "copilot_code_review", models.VendorActorUser, "ada-gh#1", 6)
		w.use("github_copilot", "copilot", models.VendorActorUser, "ada-gh#1", 7)
		w.use("github_copilot", "copilot_cli", models.VendorActorUser, "ben-gh#2", 5)
		for _, product := range models.VendorCostProducts { // a seat costs without use
			w.use("github_copilot", product, models.VendorActorUser, "idle-gh#3", 5)
		}
		w.call(signIn(ben, "claude-code", 5))
		w.pass(today)
		want := []string{fmt.Sprintf("not_on_gateway|github_copilot|ada-gh#1|copilot|%d|chat, code review|open|5-7", ada)}
		assert.Equal(w, want, w.findings())

		// Another feature is no news for someone whose finding was acknowledged.
		w.acknowledge()
		w.use("github_copilot", "copilot_app", models.VendorActorUser, "ada-gh#1", 8)
		w.pass(today)
		assert.Equal(w, []string{fmt.Sprintf("not_on_gateway|github_copilot|ada-gh#1|copilot|%d|chat, code review, Copilot app|acknowledged|5-8", ada)}, w.findings())
		assert.Len(w, w.events(), 1)
	})
}

// The first sighting of a vendor's key opens a finding, and acknowledging it says
// that the key is known, however long it isn't used.
func TestUnknownKey_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		w.use("anthropic", "claude_code", models.VendorActorAPIKey, "ci", 5)
		w.use("anthropic", "claude_code", models.VendorActorServiceAccount, "sa-1", 5)
		w.pass(today)
		assert.Equal(w, []string{"unknown_key|anthropic|ci|claude_code|0||open|5-5", "unknown_key|anthropic|sa-1|claude_code|0||open|5-5"}, w.findings())
		w.acknowledge()
		one := int64(1)
		w.create(&models.VendorUsageDay{ConnectorID: 1, Vendor: "anthropic", Product: "claude_code", Day: day(5).AddDate(0, 3, 0), ActorType: models.VendorActorAPIKey, Actor: "ci", Requests: &one})
		w.pass(today.AddDate(0, 3, 0))
		assert.Len(w, w.events(), 2)
		assert.Contains(w, w.findings()[0], "|acknowledged|")
	})
}

// The gateway's own key, or user, at a vendor opens no finding, also not of another
// type.
func TestGatewaysOwn_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		w.use("anthropic", "claude_code", models.VendorActorAPIKey, "gateway", 5)
		w.use("anthropic", "claude_code", models.VendorActorUser, "gateway@example.com", 5)
		w.pass(today)
		require.Len(w, w.findings(), 2)
		var rows []models.BypassFinding
		require.NoError(w, w.db.Find(&rows).Error)
		for _, r := range rows {
			_, after, err := SetStatus(w.db, r.ID, models.BypassGateway, 7, today)
			require.NoError(w, err)
			assert.Equal(w, uint(7), after.AcknowledgedBy)
		}
		want := w.findings()
		w.use("anthropic", "claude_code", models.VendorActorAPIKey, "gateway", 8)
		w.use("anthropic", "claude_code", models.VendorActorAPIKey, "gateway@example.com", 8)
		w.use("anthropic", "claude_code", models.VendorActorUser, "gateway@example.com", 9)
		w.pass(today)
		assert.Equal(w, want, w.findings())
		assert.Len(w, w.events(), 2)
	})
}

// Without any connector, the calls through the gateway show who has no verified
// policy, or an old client.
func TestOnGateway_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		clean, without, old, owner := w.user("clean@example.com"), w.user("without@example.com"), w.user("old@example.com"), w.user("owner@example.com")
		w.pack("acme", "1", day(1))
		w.assign("claude_code", "acme", day(1))
		for _, u := range []uint{clean, without, old, owner} {
			w.session(u, "claude_code", "acme", day(1))
		}
		change := func(r models.LLMChatRecord, f func(*models.LLMChatRecord)) models.LLMChatRecord { f(&r); return r }
		w.call(signIn(clean, "claude-code", 5))
		w.call(noPolicy(without, "claude-code", 5))
		w.call(change(signIn(without, "claude-code", 6), func(r *models.LLMChatRecord) { r.ManagedPolicyVerification = "" }))
		// Neither an App's key nor an outside token can have one.
		w.call(change(noPolicy(owner, "claude-code", 5), func(r *models.LLMChatRecord) { r.AgentTypeSource = "header" }))
		w.call(change(noPolicy(owner, "claude-code", 5), func(r *models.LLMChatRecord) { r.IdentityUserID, r.UserID = nil, owner }))
		w.call(change(noPolicy(owner, "claude-code", 5), func(r *models.LLMChatRecord) { r.SubjectVerification = "none" }))
		for i, v := range []string{"0.9.1", "0.9.2"} {
			w.call(change(signIn(old, "claude-code", 5+i), func(r *models.LLMChatRecord) { r.AgentTypeVersion, r.AgentVersionFlag = v, "below_min" }))
		}
		w.call(change(signIn(424242, "claude-code", 5), func(r *models.LLMChatRecord) { r.AgentVersionFlag = "below_min" })) // no such user
		w.pass(today)
		want := []string{
			fmt.Sprintf("old_client|||claude_code|%d|0.9.1, 0.9.2|open|5-6", old),
			fmt.Sprintf("unverified_policy|||claude_code|%d|acme|open|5-6", without),
		}
		assert.Equal(w, want, w.findings())
		w.pass(today)
		assert.Equal(w, want, w.findings())
		assert.Len(w, w.events(), 2)
	})
}

// The client says its version. However many there are in a day, only some are kept,
// and what was wrong with any of the calls is reported.
func TestOnGateway_ManyVersions_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		u := w.user("a@example.com")
		w.pack("acme", "1", day(1))
		w.assign("claude_code", "acme", day(1))
		w.session(u, "claude_code", "acme", day(1))
		for i := range maxVersions + 2 {
			r := signIn(u, "claude-code", 5)
			if i > maxVersions {
				r = noPolicy(u, "claude-code", 5)
			}
			r.AgentTypeVersion, r.AgentVersionFlag = fmt.Sprintf("0.%02d", i), "below_floor"
			w.call(r)
		}
		calls, err := flaggedCalls(w.db, day(5))
		require.NoError(w, err)
		require.Len(w, calls, 1)
		assert.Len(w, calls[0].Versions, maxVersions)
		assert.Equal(w, "0.00", calls[0].Versions[0])
		w.pass(today)
		got := w.findings()
		require.Len(w, got, 2)
		assert.Contains(w, got[0], fmt.Sprintf("old_client|||claude_code|%d|0.00, 0.01", u))
		assert.Equal(w, fmt.Sprintf("unverified_policy|||claude_code|%d|acme|open|5-5", u), got[1])
	})
}

// A missing policy is only reported for a time when a published one was certainly
// meant for the user.
func TestUnverifiedPolicy_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		names := map[uint]string{}
		calls := func(name, agent string) uint {
			u := w.user(name + "@example.com")
			names[u] = name
			for d := 3; d <= 9; d++ {
				w.call(noPolicy(u, agent, d))
			}
			return u
		}
		team := func(agent, pack string, users ...uint) uint {
			g := models.Group{Name: pack + agent}
			w.create(&g)
			for _, u := range users {
				require.NoError(w, w.db.Exec("INSERT INTO user_groups (user_id, group_id) VALUES (?, ?)", u, g.ID).Error)
			}
			w.create(&models.AgentPolicyGroupAssignment{GroupID: g.ID, AgentType: agent, PackID: pack, Priority: int(g.ID), CreatedAt: day(1), UpdatedAt: day(1)})
			return g.ID
		}
		w.pack("pilot", "1", day(1))
		w.pack("draft", "", day(1))
		w.pack("late", "1", day(6).Add(5*time.Hour))

		// A pilot team for Claude Code. The sign-in shows since when a member has it.
		outside, member, joined, unsure := calls("outside", "claude-code"), calls("member", "claude-code"), calls("joined", "claude-code"), calls("unsure", "claude-code")
		abroad := calls("abroad", "claude-code")
		w.session(outside, "claude_code", "", day(1))
		w.session(member, "claude_code", "pilot", day(1))
		w.session(joined, "claude_code", "pilot", day(7).Add(time.Hour))
		w.session(unsure, "claude_code", "", day(1)) // in the team, for nobody knows how long
		w.session(abroad, "claude_code", "pilot", day(1))
		pilot := team("claude_code", "pilot", member, joined, unsure, abroad)
		// Another sign-in ended on the first of the days, which was still the day
		// before where Studio runs.
		there := day(3).Add(2 * time.Hour).In(time.FixedZone("", -5*3600))
		w.create(&models.RefreshToken{TokenHash: "c", FamilyID: "abroad", UserID: abroad, ExpiresAt: today.AddDate(0, 0, 9), RevokedAt: &there, SignInBinding: models.SignInBinding{AgentType: "claude_code"}})

		// Everyone, but with a pack that has no version, or only since later, or
		// for teams of a rollout.
		never, late, gone := calls("never", "gemini-cli"), calls("late", "codex"), calls("gone", "codex")
		w.assign("gemini_cli", "draft", day(1))
		w.session(never, "gemini_cli", "", day(1))
		w.assign("codex", "late", day(1))
		w.session(late, "codex", "", day(1))
		// One sign-in of two is in a project, where another pack applies that is
		// not published. The call can be of either.
		w.session(gone, "codex", "late", day(1))
		project := uint(4)
		w.create(&models.AgentPolicyAssignment{AgentType: "codex", ProjectID: &project, PackID: "draft", UpdatedAt: day(1)})
		w.create(&models.PolicyClient{FamilyID: "in-project", UserID: gone, AgentType: "codex", ProjectID: &project, AssignedAt: day(1), TokenIssuedAt: day(1), TokenTTLSeconds: 3600, ExpiresAt: today.AddDate(0, 0, 1)})

		// The other sign-in was signed out on the 7th, and those of before could be
		// of either.
		ended := calls("ended", "codex")
		w.session(ended, "codex", "late", day(1))
		out := day(7).Add(12 * time.Hour)
		w.create(&models.RefreshToken{TokenHash: "a", FamilyID: "ended", UserID: ended, ExpiresAt: today.AddDate(0, 0, 9), RevokedAt: &out, SignInBinding: models.SignInBinding{AgentType: "codex", ProjectID: &project}})
		// One that ran out is the same.
		expired := calls("expired", "codex")
		w.session(expired, "codex", "late", day(1))
		w.create(&models.RefreshToken{TokenHash: "b", FamilyID: "expired", UserID: expired, ExpiresAt: day(8).Add(time.Hour), SignInBinding: models.SignInBinding{AgentType: "codex"}})

		// A rollout gives a pack without a current version to a team only.
		staged := calls("staged", "grok-build")
		w.create(&models.PolicyPackVersion{PackID: "draft", Version: "2", Content: "{}", Checksum: "sum", PublishedAt: day(1)})
		require.NoError(w, w.db.Exec("INSERT INTO user_groups (user_id, group_id) SELECT ?, ?", staged, pilot).Error)
		w.create(&models.PolicyRollout{PackID: "draft", Version: "2", GroupIDs: []uint{pilot}, State: models.PolicyRolloutActive, CreatedAt: day(8)})
		w.assign("grok_build", "draft", day(1))
		w.session(staged, "grok_build", "", day(1))

		w.pass(today)
		var rows []models.BypassFinding
		require.NoError(w, w.db.Order("id").Find(&rows).Error)
		got := map[string]string{}
		for _, r := range rows {
			got[names[r.UserID]] = fmt.Sprintf("%s %s %s", r.Type, r.Detail, r.FirstSeenAt.UTC().Format("02"))
		}
		assert.Equal(w, map[string]string{
			"member": "unverified_policy pilot 03",
			"joined": "unverified_policy pilot 08",
			"abroad": "unverified_policy pilot 04",
			"late":   "unverified_policy late 07",
			// Not from when the sign-in had its policy, the 2nd.
			"ended":   "unverified_policy late 08",
			"expired": "unverified_policy late 09",
		}, got)

		// A new assignment starts anew.
		require.NoError(w, w.db.Where("1 = 1").Delete(&models.BypassFinding{}).Error)
		require.NoError(w, w.db.Model(&models.AgentPolicyAssignment{}).Where("pack_id = 'late'").UpdateColumn("updated_at", day(9).Add(23*time.Hour)).Error)
		w.pass(today)
		assert.NotContains(w, strings.Join(w.findings(), " "), fmt.Sprintf("|%d|", late), "the days before the assignment don't count")
	})
}

// An acknowledged finding is quiet until there is something new.
func TestAcknowledged_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		u := w.user("a@example.com")
		old := func(d int, version string) {
			r := signIn(u, "claude-code", d)
			r.AgentTypeVersion, r.AgentVersionFlag = version, "below_floor"
			w.call(r)
		}
		w.use("anthropic", "claude_code", models.VendorActorUser, "b@example.com", 4)
		old(4, "0.9")
		w.pass(today)
		w.acknowledge()
		w.use("anthropic", "claude_code", models.VendorActorUser, "b@example.com", 5, 9)
		old(6, "0.9")
		w.pass(today)
		assert.Equal(w, []string{"not_on_gateway|anthropic|b@example.com|claude_code|0||acknowledged|4-9", fmt.Sprintf("old_client|||claude_code|%d|0.9|acknowledged|4-6", u)}, w.findings())
		assert.Len(w, w.events(), 2)

		// The client says its version, so another one is shown and opens nothing.
		for i := range 40 {
			old(8, fmt.Sprintf("0.8.%d-%s", i, strings.Repeat("x", 30)))
		}
		w.pass(today)
		after := w.findings()
		assert.Contains(w, after[1], "|0.9, 0.8.")
		assert.Contains(w, after[1], "|acknowledged|4-8")
		for range 3 {
			w.pass(today)
		}
		assert.Equal(w, after, w.findings())
		assert.Len(w, w.events(), 2)

		// It comes back after more than 30 quiet days.
		later := today.AddDate(0, 0, 35)
		one := int64(1)
		w.create(&models.VendorUsageDay{ConnectorID: 1, Vendor: "anthropic", Product: "claude_code", Day: models.UTCDay(later).AddDate(0, 0, -1), ActorType: models.VendorActorUser, Actor: "b@example.com", Requests: &one})
		w.pass(later)
		assert.Contains(w, w.findings()[0], "|open|4-")
		assert.Len(w, w.events(), 3)
	})
}

// Another policy that applies to the user is new. The same calls are not, also if
// there are more packs than can be listed.
func TestAcknowledged_Policy_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		u := w.user("a@example.com")
		w.call(noPolicy(u, "claude-code", 9))
		w.assign("claude_code", "none", day(1))
		w.session(u, "claude_code", "", day(1))
		assign := func(id string) {
			w.pack(id, "1", day(1))
			require.NoError(w, w.db.Model(&models.AgentPolicyAssignment{}).Where("1 = 1").UpdateColumns(map[string]any{"pack_id": id}).Error)
		}
		for i, id := range []string{"first", "second", strings.Repeat("l", 250)} {
			assign(id)
			w.pass(today)
			assert.Len(w, w.events(), min(i+1, 2))
			w.acknowledge()
			w.pass(today)
			assert.Len(w, w.events(), min(i+1, 2))
		}
		assert.Equal(w, []string{fmt.Sprintf("unverified_policy|||claude_code|%d|first, second|acknowledged|9-9", u)}, w.findings())
	})
}

// A disabled user can still use the agent at the vendor. Of a deleted one there is
// no finding, and what the vendor goes on to report is nobody's, not that of a
// later user with the address.
func TestUsersThatGo_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		disabled := w.user("disabled@example.com")
		require.NoError(w, w.db.Model(&models.User{}).Where("id = ?", disabled).Update("disabled", true).Error)
		w.use("anthropic", "claude_code", models.VendorActorUser, "disabled@example.com", 5)
		first := w.user("sam@example.com")
		w.use("anthropic", "claude_code", models.VendorActorUser, "sam@example.com", 4, 5)
		w.pass(today)
		of := func(user uint) string {
			return fmt.Sprintf("not_on_gateway|anthropic|disabled@example.com|claude_code|%d||open|5-5", user)
		}
		assert.Equal(w, []string{of(disabled), fmt.Sprintf("not_on_gateway|anthropic|sam@example.com|claude_code|%d||open|4-5", first)}, w.findings())

		require.NoError(w, models.DeleteUserBypassFindings(w.db, first))
		require.NoError(w, w.db.Model(&models.User{}).Where("id = ?", first).Update("deleted_at", day(6).Add(time.Hour)).Error)
		assert.Equal(w, []string{of(disabled)}, w.findings())
		w.use("anthropic", "claude_code", models.VendorActorUser, "sam@example.com", 6)
		w.pass(today)
		assert.Equal(w, "not_on_gateway|anthropic|sam@example.com|claude_code|0||open|4-6", w.findings()[1])
		w.acknowledge()

		second := w.user("Sam@example.com")
		w.pass(today)
		assert.Equal(w, "not_on_gateway|anthropic|sam@example.com|claude_code|0||acknowledged|4-6", w.findings()[1], "the days of the first one")
		w.use("anthropic", "claude_code", models.VendorActorUser, "sam@example.com", 8, 9)
		n := len(w.events())
		w.pass(today)
		assert.Equal(w, fmt.Sprintf("not_on_gateway|anthropic|sam@example.com|claude_code|%d||open|8-9", second), w.findings()[1], "a finding of the second one, from their first day")
		assert.Len(w, w.events(), n+1)
		w.acknowledge()
		want := w.findings()
		w.pass(today)
		assert.Equal(w, want, w.findings(), "the first one's days don't come back")
		assert.Len(w, w.events(), n+1)
	})
}

// A finding that a pass stored while its user was deleted goes with the next one.
func TestFindingsOfDeletedUsers_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		gone, here := w.user("gone@example.com"), w.user("here@example.com")
		require.NoError(w, w.db.Delete(&models.User{}, gone).Error)
		for _, u := range []uint{gone, here, 0} {
			w.create(&models.BypassFinding{Type: models.BypassOldClient, AgentType: "codex", UserID: u, Status: models.BypassOpen, FirstSeenAt: day(1), LastSeenAt: day(1)})
		}
		w.pass(today)
		assert.Len(w, w.findings(), 2)
	})
}

// An account made after the first sighting gets the finding: the use was theirs.
func TestAccountMadeLater_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		w.use("anthropic", "claude_code", models.VendorActorUser, "new@example.com", 4)
		w.pass(today)
		w.acknowledge()
		u := w.user("new@example.com")
		w.use("anthropic", "claude_code", models.VendorActorUser, "new@example.com", 8)
		w.pass(today)
		assert.Equal(w, []string{fmt.Sprintf("not_on_gateway|anthropic|new@example.com|claude_code|%d||acknowledged|4-8", u)}, w.findings())
	})
}

// An acknowledgement is for one person: a finding that moves to another user is
// that one's new finding.
func TestFindingMoves_Postgres(t *testing.T) {
	for name, test := range map[string]struct {
		vendor, product, actor, agent string
		// moveTo makes the vendor's use that of a user, or of nobody.
		moveTo func(w world, user uint)
	}{
		"address": {"anthropic", "claude_code", "sam@example.com", "claude_code", func(w world, user uint) {
			users := w.db.Model(&models.User{})
			require.NoError(w, users.Where("email = ?", "sam@example.com").Update("email", "earlier@example.com").Error)
			require.NoError(w, w.db.Model(&models.User{}).Where("id = ?", user).Update("email", "sam@example.com").Error)
		}},
		"mapping": {"github_copilot", "copilot_chat", "sam-gh#7", "copilot", func(w world, user uint) {
			require.NoError(w, w.db.Where("1 = 1").Delete(&models.VendorIdentity{}).Error)
			if user != 0 {
				w.create(&models.VendorIdentity{Vendor: "github_copilot", Actor: "7", UserID: user})
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			eachEngine(t, func(w world) {
				w.connector(test.vendor, day(1))
				first, second := w.user("first@example.com"), w.user("second@example.com")
				detail := map[string]string{"copilot_chat": "chat"}[test.product]
				is := func(user uint, status string, from, to int, told ...uint) {
					w.Helper()
					w.pass(today)
					w.pass(today) // changes nothing
					assert.Equal(w, []string{fmt.Sprintf("not_on_gateway|%s|%s|%s|%d|%s|%s|%d-%d", test.vendor, test.actor, test.agent, user, detail, status, from, to)}, w.findings())
					var users []uint
					for _, e := range w.events() {
						users = append(users, e.UserID)
					}
					assert.ElementsMatch(w, told, users)
				}
				test.moveTo(w, first)
				w.use(test.vendor, test.product, models.VendorActorUser, test.actor, 4)
				is(first, "open", 4, 4, first)
				w.acknowledge()
				w.use(test.vendor, test.product, models.VendorActorUser, test.actor, 5)
				test.moveTo(w, first)
				is(first, "acknowledged", 4, 5, first) // the same person

				test.moveTo(w, second)
				is(second, "open", 4, 5, first, second)
				var f models.BypassFinding
				require.NoError(w, w.db.First(&f).Error)
				assert.Zero(w, f.AcknowledgedBy)
				assert.Nil(w, f.AcknowledgedAt)
				w.acknowledge()
				is(second, "acknowledged", 4, 5, first, second)

				// Also with a time in between when it is nobody's.
				test.moveTo(w, 0)
				is(0, "open", 4, 5, first, second, 0)
				test.moveTo(w, first)
				is(first, "open", 4, 5, first, second, 0)
			})
		})
	}
}

// One source that fails doesn't stop the other one.
func TestPass_Failure(t *testing.T) {
	w := world{T: t, db: pgtest.OpenSQLite(t)}
	require.NoError(t, models.InitModels(w.db))
	w.f = &finder{db: w.db}
	u := w.user("a@example.com")
	r := signIn(u, "claude-code", 5)
	r.AgentVersionFlag = "below_floor"
	w.call(r)
	require.NoError(t, w.db.Migrator().DropTable(&models.VendorConnector{}))
	w.f.now = func() time.Time { return today }
	assert.ErrorContains(t, w.f.pass(t.Context(), func() bool { return true }), "read the vendors' usage")
	assert.Len(t, w.findings(), 1)
	assert.Empty(t, w.events()[0].URL, "without a site URL")
}

func TestSetStatus(t *testing.T) {
	w := world{T: t, db: pgtest.OpenSQLite(t)}
	require.NoError(t, models.InitModels(w.db))
	key := models.BypassFinding{Type: models.BypassUnknownKey, Vendor: "anthropic", Actor: "ci", Status: models.BypassOpen, FirstSeenAt: day(1), LastSeenAt: day(1)}
	user := models.BypassFinding{Type: models.BypassOldClient, AgentType: "codex", UserID: 3, Status: models.BypassOpen, FirstSeenAt: day(1), LastSeenAt: day(1)}
	w.create(&key)
	w.create(&user)
	set := func(id uint, status string) (models.BypassFinding, error) {
		_, after, err := SetStatus(w.db, id, status, 9, today)
		return after, err
	}
	f, err := set(key.ID, models.BypassAcknowledged)
	require.NoError(t, err)
	assert.Equal(t, []any{models.BypassAcknowledged, uint(9), today}, []any{f.Status, f.AcknowledgedBy, *f.AcknowledgedAt})
	f, err = set(key.ID, models.BypassOpen)
	require.NoError(t, err)
	assert.Equal(t, []any{models.BypassOpen, uint(0), (*time.Time)(nil)}, []any{f.Status, f.AcknowledgedBy, f.AcknowledgedAt})
	_, err = set(user.ID, models.BypassGateway)
	assert.ErrorIs(t, err, ErrStatus, "not a vendor's actor")
	_, err = set(key.ID, "closed")
	assert.ErrorIs(t, err, ErrStatus)
	_, err = set(99, models.BypassOpen)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestJoinDetails(t *testing.T) {
	assert.Equal(t, "1.0, 1.1", joinDetails("1.0", []string{"1.0", "1.1", ""}))
	assert.Equal(t, "a b", joinDetails("", []string{"a, b"}), "a client can't add a second one")
	full := strings.Repeat("ä", 200)
	assert.Equal(t, full+", c", joinDetails(full, []string{strings.Repeat("b", 60), "c"}), "what is there stays")
	assert.Len(t, []rune(joinDetails(full, []string{strings.Repeat("b", 53)})), maxDetail)
}

// One pass a day, by the replica that leads, and another try after one that failed.
func TestDaily_Postgres(t *testing.T) {
	eachEngine(t, testDaily)
}

func testDaily(w world) {
	t := w.T
	now, leads := today, false
	w.f = &finder{db: w.db, now: func() time.Time { return now }}
	daily := func() error { return w.f.daily(t.Context(), func() bool { return leads }) }
	w.connector("anthropic", day(1))
	w.use("anthropic", "claude_code", models.VendorActorAPIKey, "a", 9)
	require.NoError(t, daily())
	assert.Empty(t, w.findings(), "does not lead")
	leads = true
	require.NoError(t, w.db.Exec("ALTER TABLE vendor_usage_days RENAME TO away").Error)
	require.Error(t, daily())
	require.NoError(t, w.db.Exec("ALTER TABLE away RENAME TO vendor_usage_days").Error)
	require.NoError(t, daily())
	assert.Len(t, w.findings(), 1)
	w.use("anthropic", "claude_code", models.VendorActorAPIKey, "b", 9)
	now = now.Add(time.Hour)
	require.NoError(t, daily())
	assert.Len(t, w.findings(), 1, "done today")
	now = now.Add(24 * time.Hour)
	require.NoError(t, daily())
	assert.Len(t, w.findings(), 2)
}

// Two replicas can both make the day's pass, when the lease moves. Each finding is
// opened once, and has all that was seen.
func TestDaily_Replicas_Postgres(t *testing.T) {
	eachEngine(t, func(w world) {
		w.connector("anthropic", day(1))
		u := w.user("a@example.com")
		const actors = 40
		for i := range actors {
			w.use("anthropic", "claude_code", models.VendorActorAPIKey, fmt.Sprintf("key-%d", i), 5, 6)
		}
		for i, v := range []string{"0.8", "0.9"} {
			r := signIn(u, "claude-code", 5+i)
			r.AgentTypeVersion, r.AgentVersionFlag = v, "below_min"
			w.call(r)
		}
		race := func(at time.Time) {
			t.Helper()
			for _, err := range pgtest.Concurrently(2, func(int) error {
				f := &finder{db: w.db, now: func() time.Time { return at }}
				var err error
				for range 20 { // SQLite can be busy: the next look tries again
					if err = f.daily(w.Context(), func() bool { return true }); err == nil {
						return nil
					}
					time.Sleep(20 * time.Millisecond)
				}
				return err
			}) {
				require.NoError(w, err)
			}
		}
		race(today)
		found := w.findings()
		require.Len(w, found, actors+1)
		assert.Contains(w, found, fmt.Sprintf("old_client|||claude_code|%d|0.8, 0.9|open|5-6", u))
		assert.Len(w, w.events(), actors+1)

		// The same for findings that open again.
		w.acknowledge()
		later := today.AddDate(0, 0, 40)
		r := signIn(u, "claude-code", 9)
		r.TimeStamp, r.AgentTypeVersion, r.AgentVersionFlag = later.AddDate(0, 0, -1), "0.7", "below_min"
		w.call(r)
		race(later)
		assert.Contains(w, w.findings(), fmt.Sprintf("old_client|||claude_code|%d|0.8, 0.9, 0.7|open|5-49", u))
		assert.Len(w, w.events(), actors+2)
	})
}
