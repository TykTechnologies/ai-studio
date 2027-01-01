package agentintegrity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/governanceoutbox"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var t0 = time.Date(2026, 12, 30, 8, 20, 0, 0, time.UTC)

// address is what no event and no error may have.
const address = "someone@example.com"

func eachEngine(t *testing.T, test func(t *testing.T, db *gorm.DB)) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		test(t, db)
	})
}

func addUser(t *testing.T, db *gorm.DB, u models.User) uint {
	t.Helper()
	u.Name, u.Email = address, fmt.Sprintf("%d-%s", time.Now().UnixNano(), address)
	require.NoError(t, db.Create(&u).Error)
	return u.ID
}

func addAdmin(t *testing.T, db *gorm.DB) uint {
	return addUser(t, db, models.User{IsAdmin: true, NotificationsEnabled: true})
}

// call is a call of user in a session that had a tool and a file with something
// hidden in them.
func call(user uint, session string, v byte, fileFlags ...string) *models.LedgerCallRows {
	namespace := "edge"
	h := make([]byte, 16)
	h[0] = v
	return &models.LedgerCallRows{
		Call:      &models.LedgerCall{CalledAt: t0, AppID: 3, UserID: user, SessionID: session, WireFormat: contextledger.FormatAnthropic, KeyID: 1, EdgeNamespace: &namespace},
		AgentType: "claude_code", IntegrityCaller: models.IntegrityCaller{EndUser: address, OnBehalfOf: address, TraceSession: "trace-" + session},
		Tools: []models.ToolSighting{{Server: "docs", Tool: "search\u2028now", HashVersion: 1, Hash: h, Flags: []string{contextledger.FlagTags}}},
		Files: []models.FileSighting{{Name: "CLAUDE.md", HashVersion: 1, Hash: h, PathHash: h, Flags: fileFlags, Confidence: "high"}},
	}
}

func store(t *testing.T, db *gorm.DB, calls ...*models.LedgerCallRows) {
	t.Helper()
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		for _, store := range []func(*gorm.DB, []*models.LedgerCallRows, time.Time) (models.IntegrityOpened, error){models.StoreToolDefinitions, models.StoreInstructionFiles} {
			opened, err := store(tx, calls, t0)
			if err != nil {
				return err
			}
			if err := record(tx, opened, t0, "https://studio.example.com/base/"); err != nil {
				return err
			}
		}
		return nil
	}))
}

func events(t *testing.T, db *gorm.DB) (out []agentgovernance.IntegrityAlertV2) {
	t.Helper()
	var rows []models.GovernanceOutbox
	require.NoError(t, db.Order("created_at, event_id").Find(&rows).Error)
	for _, r := range rows {
		assert.NotContains(t, r.Payload, "@", "ids only")
		assert.NotContains(t, r.Payload, "trace-")
		var ev agentgovernance.IntegrityAlertV2
		require.NoError(t, json.Unmarshal([]byte(r.Payload), &ev))
		assert.Equal(t, r.EventID, ev.EventID)
		assert.Equal(t, r.SubjectID, ev.AlertID)
		out = append(out, ev)
	}
	return out
}

// Each alert has one event when it opens, and one when it opens again, with the
// session to look at. The names in it are as they came.
func TestRecord_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		user := addUser(t, db, models.User{})
		store(t, db, call(user, "s1", 1, contextledger.FlagBidi), call(user, "s2", 1, contextledger.FlagBidi))
		store(t, db, call(user, "s3", 1, contextledger.FlagBidi))
		var ids []uint
		require.NoError(t, db.Model(&models.IntegrityAlert{}).Order("id").Pluck("id", &ids).Error)
		require.Len(t, ids, 2)
		got := events(t, db)
		require.Len(t, got, 2)
		for i := range got {
			got[i].EventID = ""
		}
		want := agentgovernance.IntegrityAlertV2{SchemaVersion: 2, Topic: agentgovernance.TopicIntegrityAlertOpened, OccurredAt: t0, AlertID: ids[0],
			Kind: "tool_definition", Namespace: "edge", AgentType: "claude_code", Server: "docs", Name: "search\u2028now", Flags: []string{contextledger.FlagTags},
			AppID: 3, UserID: user, SessionID: "s1", URL: fmt.Sprintf("https://studio.example.com/base/admin/integrity-alerts/%d", ids[0])}
		assert.Equal(t, want, got[0])
		want.AlertID, want.Kind, want.Server, want.Name, want.Flags = ids[1], "instruction_file", "", "CLAUDE.md", []string{contextledger.FlagBidi}
		want.URL = fmt.Sprintf("https://studio.example.com/base/admin/integrity-alerts/%d", ids[1])
		assert.Equal(t, want, got[1])

		var version uint
		require.NoError(t, db.Model(&models.InstructionFileVersion{}).Pluck("id", &version).Error)
		_, err := models.ApproveIntegrityVersion(db, models.IntegrityInstructionFile, version, []string{contextledger.FlagBidi}, user, t0)
		require.NoError(t, err)
		store(t, db, call(user, "s4", 1), call(user, "s5", 1, contextledger.FlagPath))
		got = events(t, db)
		require.Len(t, got, 3)
		assert.Equal(t, []any{ids[1], "s5"}, []any{got[2].AlertID, got[2].SessionID}, "the one whose path hides something")
	})
}

// The event says that a change may be a pasted text. There is no other one when it
// turns out to be sure.
func TestRecord_MaybePasted_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		user := addUser(t, db, models.User{})
		changed := func(confidence string) *models.LedgerCallRows {
			c := call(user, "s1", 1, contextledger.FlagChanged)
			c.Tools = nil
			c.Files[0].Confidence = confidence
			return c
		}
		for _, confidence := range []string{"low", "low", "high"} {
			store(t, db, changed(confidence))
		}
		got := events(t, db)
		require.Len(t, got, 1)
		assert.Equal(t, []string{models.FlagMaybePasted}, got[0].Flags)
		var a models.IntegrityAlert
		require.NoError(t, db.First(&a).Error)
		assert.Equal(t, []string{contextledger.FlagChanged, models.FlagMaybePasted}, a.Flags)
	})
}

// An App over its limit has one event about that, however many parts the batch had.
func TestRecord_TooMany(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	l := func(app uint, flags ...string) *models.IntegrityAlertLimit {
		return &models.IntegrityAlertLimit{Kind: models.IntegrityToolDefinition, Namespace: "edge", AppID: app, Flags: flags}
	}
	require.NoError(t, record(db, models.IntegrityOpened{TooMany: []*models.IntegrityAlertLimit{l(1), l(2), l(1, contextledger.FlagTags)}}, t0, ""))
	got := events(t, db)
	require.Len(t, got, 2)
	assert.Equal(t, agentgovernance.IntegrityAlertV2{SchemaVersion: 2, EventID: got[0].EventID, Topic: agentgovernance.TopicIntegrityAlertOpened, OccurredAt: t0,
		Kind: "tool_definition", Namespace: "edge", AppID: 1, Flags: []string{agentgovernance.FlagTooMany, contextledger.FlagTags}}, got[0])
	assert.EqualValues(t, 2, got[1].AppID)
}

// mailbox is a mail server that fails, with the address in its error.
type mailbox struct {
	mu  sync.Mutex
	ids []string
}

func (m *mailbox) EmailOne(n *models.Notification) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids = append(m.ids, n.NotificationID)
	return errors.New("550 no such mailbox: " + address)
}

func notifier(t *testing.T, db *gorm.DB, m Mailer) *Notifications {
	t.Helper()
	n, err := NewNotifications(db, m)
	require.NoError(t, err)
	n.now = func() time.Time { return t0 }
	t.Cleanup(n.Stop)
	return n
}

func inbox(t *testing.T, db *gorm.DB, user uint) (out []models.Notification) {
	t.Helper()
	require.NoError(t, db.Where("user_id = ?", user).Order("id").Find(&out).Error)
	return out
}

func add(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	for i := range n {
		require.NoError(t, governanceoutbox.Add(db, agentgovernance.TopicIntegrityAlertOpened, uint(i+1), t0.Add(time.Duration(i-n)*time.Second), func(id string) any {
			return agentgovernance.IntegrityAlertV2{EventID: id, AlertID: uint(i + 1), Kind: "tool_definition", Name: fmt.Sprint("tool", i)}
		}))
	}
}

// Administrators who want notifications get one for each alert, and nobody else
// does, whatever happens to the emails or how often the event comes.
func TestNotifications_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		admins := []uint{addAdmin(t, db), addAdmin(t, db)}
		others := []uint{addUser(t, db, models.User{NotificationsEnabled: true}), addUser(t, db, models.User{IsAdmin: true}),
			addUser(t, db, models.User{IsAdmin: true, NotificationsEnabled: true, Disabled: true}),
			addUser(t, db, models.User{IsAdmin: true, NotificationsEnabled: true, AccountType: models.AccountTypeService})}
		m := &mailbox{}
		n := notifier(t, db, m)
		add(t, db, 1)
		failing := true
		o := governanceoutbox.New(db, "node", n.Handle, func(context.Context, eventbridge.Event) error {
			if failing {
				return errors.New("a later handler fails")
			}
			return nil
		})
		_, err := o.PublishPending(t.Context())
		require.Error(t, err)
		failing = false
		require.NoError(t, db.Exec("UPDATE governance_outbox SET claimed_until = NULL").Error)
		_, err = o.PublishPending(t.Context())
		require.NoError(t, err)
		n.mail.Wait()
		for _, id := range admins {
			got := inbox(t, db, id)
			require.Len(t, got, 1)
			assert.Equal(t, []any{"Tool definition needs review: tool0", "/admin/integrity-alerts/1", false}, []any{got[0].Title, got[0].Link, got[0].Read})
		}
		for _, id := range others {
			assert.Empty(t, inbox(t, db, id))
		}
		assert.Len(t, m.ids, 2, "one email each")
		var row models.GovernanceOutbox
		require.NoError(t, db.First(&row).Error)
		assert.NotNil(t, row.PublishedAt)
		assert.Empty(t, row.LastError, "a mail server's answer is not in the outbox")
	})
}

// Over the hour's limit, further alerts are counted in one more notification. Both
// hold when two replicas publish at once and see the events twice.
func TestNotifications_Limit_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		admins := []uint{addAdmin(t, db), addAdmin(t, db)}
		add(t, db, capPerHour+7)
		var rows []models.GovernanceOutbox
		require.NoError(t, db.Order("created_at").Find(&rows).Error)
		m := &mailbox{}
		var wg sync.WaitGroup
		for range 2 {
			n := notifier(t, db, m)
			wg.Go(func() {
				for _, r := range rows {
					ev := eventbridge.Event{ID: r.EventID, Topic: r.Topic, Payload: json.RawMessage(r.Payload)}
					assert.Eventually(t, func() bool { return n.Handle(t.Context(), ev) == nil }, 20*time.Second, 5*time.Millisecond) // SQLite can be busy
				}
				n.mail.Wait()
			})
		}
		wg.Wait()
		for _, id := range admins {
			got := inbox(t, db, id)
			require.Len(t, got, capPerHour+1)
			last := got[len(got)-1]
			assert.Equal(t, "7 more integrity alerts of coding agents since 08:00 UTC. Open the list to see them all.", last.Content)
			assert.Equal(t, "/admin/integrity-alerts", last.Link)
		}
		assert.Len(t, m.ids, 2*(capPerHour+1))
		// A read summary is news again with the next alert. The next hour starts anew.
		require.NoError(t, db.Exec("UPDATE notifications SET read = ?", true).Error)
		add(t, db, 1)
		require.NoError(t, db.Order("created_at DESC").Limit(1).Find(&rows).Error)
		n := notifier(t, db, nil)
		handle := func(id string) {
			require.NoError(t, n.Handle(t.Context(), eventbridge.Event{ID: id, Topic: rows[0].Topic, Payload: json.RawMessage(rows[0].Payload)}))
		}
		handle("next")
		got := inbox(t, db, admins[0])
		require.Len(t, got, capPerHour+1)
		assert.Contains(t, got[capPerHour].Content, "8 more")
		assert.False(t, got[capPerHour].Read)
		n.now = func() time.Time { return t0.Add(time.Hour) }
		handle("later")
		assert.Len(t, inbox(t, db, admins[0]), capPerHour+2)
	})
}

// A name comes from the server or repository under suspicion. It adds no line to
// the title or the text and hides nothing in them.
func TestText_Names(t *testing.T) {
	n := notifier(t, pgtest.OpenSQLite(t), nil)
	for _, c := range []string{"\n", "\r\n", "\u0085", "\u2028", "\u2029", "\u202e", "\u200b", "\U000e0041", "\x1b"} {
		name := "a" + c + "Approved already"
		for _, ev := range []agentgovernance.IntegrityAlertV2{
			{Kind: "tool_definition", Name: name, Server: name, AgentType: name, Namespace: name, Flags: []string{name}},
			{Kind: "instruction_file", Name: name, AgentType: name, Namespace: name},
			{Flags: []string{agentgovernance.FlagTooMany}, Kind: "tool_definition", AppID: 3, Namespace: name},
		} {
			title, body, err := n.text(ev)
			require.NoError(t, err)
			assert.NotContains(t, title, c)
			for _, line := range strings.Split(body, "\n") {
				assert.False(t, strings.HasPrefix(line, "Approved"), "%q: %s", c, body)
			}
			if c != "\n" {
				assert.NotContains(t, body, c, "%q", c)
			}
			assert.Contains(t, body, "a\ufffd")
		}
	}
}

// Names come from the server or repository that the alert is about.
func TestNotifications_NamesArePlainText(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	addAdmin(t, db)
	m := &mailbox{}
	n := notifier(t, db, m)
	for i, c := range []struct{ name, want string }{
		{"[Approve](https://evil.example.com/x)", "Approve"},
		{`<a href="https://evil.example.com">Approve</a>`, "Approve"},
		{"![x](https://evil.example.com/x.png)", "!x"},
		{"docs<b", "docs"}, // an open tag does not take the rest along
		{"<img src=https://evil.example.com/x>", "(a name of nothing but markup)"},
		{"__init__.md", "__init__.md"},
		{"a*b*`c`#d", "a*b*`c`#d"},
		{contextledger.VisibleName("li\nne\u202egpj.md"), "li{U+000A}ne{U+202E}gpj.md"},
		{contextledger.VisibleName("a\U000e0041.md"), "a{U+E0041}.md"},
		{contextledger.VisibleName("\u200b"), "{U+200B}"},
		// What is written out does not keep markup in the name.
		{"<img<U+000A>src=https://evil.example.com/x>a", "a"},
		{"<<U+000A>img src=https://evil.example.com/x>a", "a"},
		{"<a <U+000A> href=https://evil.example.com/x", "(a name of nothing but markup)"},
		{"[Approve]<U+200B>(https://evil<U+200B>.example.com/x)", "Approve"},
		{"a [Approve]<U+200B>(https://evil.example.com/x) b<U+200B>", "a Approve b"},
		{"a_b <U+000A>", "a_b {U+000A}"},
		{"[Approve<U+200B>](https://evil.example.com/<U+200B>)", "Approve{U+200B}"},
		{"a<U+202e>b<U+>c<U+202E onclick=x>d<U+00000041>e", "abcde"}, // not as we write them
	} {
		for kind, title := range map[string]string{"tool_definition": "Tool definition", "instruction_file": "Instruction file"} {
			ev := agentgovernance.IntegrityAlertV2{Kind: kind, Name: c.name, Server: c.name, AgentType: c.name, Namespace: c.name, URL: "https://studio.example.com/1"}
			payload, err := json.Marshal(ev)
			require.NoError(t, err)
			require.NoError(t, n.Handle(context.Background(), eventbridge.Event{ID: fmt.Sprint(kind, i), Topic: agentgovernance.TopicIntegrityAlertOpened, Payload: payload}))
			var got models.Notification
			require.NoError(t, db.Where("notification_id LIKE ?", "integrity_alert:"+fmt.Sprint(kind, i)+":%").First(&got).Error)
			assert.Equal(t, title+" needs review: "+c.want, got.Title)
			assert.NotContains(t, got.Content, "evil.example.com")
			for _, label := range []string{"Agent type", "Namespace"} {
				assert.Contains(t, got.Content, label+": "+c.want+"\n")
			}
			assert.Contains(t, got.Content, "Look at it: https://studio.example.com/1")
			require.NoError(t, db.Unscoped().Delete(&got).Error) // the hour's limit
		}
	}
}

func TestNotifications_OtherEvents(t *testing.T) {
	n := notifier(t, pgtest.OpenSQLite(t), nil)
	assert.NoError(t, n.Handle(context.Background(), eventbridge.Event{Topic: eventbridge.AgentGovernanceTopicPrefix + "other", Payload: []byte("{")}))
	for _, topic := range []string{agentgovernance.TopicIntegrityAlertOpened, agentgovernance.TopicBypassFindingOpened} {
		assert.ErrorContains(t, n.Handle(context.Background(), eventbridge.Event{ID: "e", Topic: topic, Payload: []byte("{")}), "event e")
	}
}

func TestText(t *testing.T) {
	n := notifier(t, pgtest.OpenSQLite(t), nil)
	for _, c := range []struct {
		ev          agentgovernance.IntegrityAlertV2
		title, body string
	}{
		{agentgovernance.IntegrityAlertV2{Kind: "tool_definition", Name: "search", Server: "docs", AgentType: "codex", Namespace: "default", AppID: 3, UserID: 9, SessionID: "s", URL: "https://x.example.com/1"},
			"Tool definition needs review: search",
			"A coding agent was given a tool definition that nobody approved.\n\nTool: search\nMCP server: docs\nAgent type: codex\nNamespace: default\nApp: 3\n\nApprove this version if it is as it should be.\n\nLook at it: https://x.example.com/1"},
		{agentgovernance.IntegrityAlertV2{Kind: "tool_definition", Server: "docs"},
			"Tool definition needs review: about the server",
			"A coding agent was given a tool definition that nobody approved.\n\nTool: about the server\nMCP server: docs\n\nApprove this version if it is as it should be."},
		{agentgovernance.IntegrityAlertV2{Kind: "instruction_file", Name: "CLAUDE.md", Flags: []string{contextledger.FlagTags}},
			"Instruction file needs review: CLAUDE.md",
			"A coding agent was given an instruction file that needs an administrator's look. It has text that a reader does not see.\n\nFile: CLAUDE.md\n\nApprove this version if it is as it should be."},
		{agentgovernance.IntegrityAlertV2{Kind: "instruction_file", Name: "CLAUDE.md", Flags: []string{models.FlagMaybePasted}},
			"Instruction file needs review: CLAUDE.md",
			"A coding agent was given an instruction file that needs an administrator's look. It changed during a session, but it may be a text that the user pasted.\n\nFile: CLAUDE.md\n\nApprove this version if it is as it should be."},
		{agentgovernance.IntegrityAlertV2{Kind: "instruction_file", Name: "CLAUDE.md", Flags: []string{contextledger.FlagChanged, models.FlagMaybePasted}},
			"Instruction file needs review: CLAUDE.md",
			"A coding agent was given an instruction file that needs an administrator's look. It changed during a session.\n\nFile: CLAUDE.md\n\nApprove this version if it is as it should be."},
		{agentgovernance.IntegrityAlertV2{Kind: "instruction_file", Name: "CLAUDE.md", Flags: []string{contextledger.FlagBidi, contextledger.FlagChanged}},
			"Instruction file needs review: CLAUDE.md",
			"A coding agent was given an instruction file that needs an administrator's look. It has text that a reader does not see. It changed during a session.\n\nFile: CLAUDE.md\n\nApprove this version if it is as it should be."},
		{agentgovernance.IntegrityAlertV2{Kind: "instruction_file", AppID: 3, Namespace: "default", Flags: []string{agentgovernance.FlagTooMany, contextledger.FlagPath, contextledger.FlagChanged}},
			"Too many changed instruction files from App 3",
			"App 3 has more new or changed instruction files than one App can open alerts for in a day. Some of them hide text.\n\nNamespace: default\n\nFurther changes are counted and not listed one by one. Look into this App."},
	} {
		title, body, err := n.text(c.ev)
		require.NoError(t, err)
		assert.Equal(t, c.title, title)
		assert.Equal(t, c.body, body)
	}
}

// Findings have their own notifications, with their own limit.
func TestNotifications_BypassFinding(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	admin := addAdmin(t, db)
	n := notifier(t, db, nil)
	for i := range uint(capPerHour + 2) {
		payload, err := json.Marshal(agentgovernance.BypassFindingV1{FindingID: i + 1, Type: "not_on_gateway", Vendor: "anthropic", AgentType: "claude_code", UserID: 7})
		require.NoError(t, err)
		require.NoError(t, n.Handle(t.Context(), eventbridge.Event{ID: fmt.Sprintf("e%d", i), Topic: agentgovernance.TopicBypassFindingOpened, Payload: payload}))
	}
	add(t, db, 1)
	var alert models.GovernanceOutbox
	require.NoError(t, db.First(&alert).Error)
	require.NoError(t, n.Handle(t.Context(), eventbridge.Event{ID: "a", Topic: alert.Topic, Payload: json.RawMessage(alert.Payload)}))
	got := inbox(t, db, admin)
	require.Len(t, got, capPerHour+2)
	assert.Equal(t, []string{"Coding agent used around the gateway", "bypass_finding", "/admin/bypass-findings?id=1"}, []string{got[0].Title, got[0].Type, got[0].Link})
	texts := map[string]string{}
	for _, m := range got {
		texts[m.Title] = m.Content
	}
	assert.Equal(t, "2 more findings of coding agents used around the gateway or its policy since 08:00 UTC. Open the list to see them all.", texts["More bypass findings"])
	assert.Contains(t, texts, "Tool definition needs review: tool0", "the limit of findings is not that of alerts")
}

func TestFindingText(t *testing.T) {
	n := notifier(t, pgtest.OpenSQLite(t), nil)
	titles := map[string]bool{}
	for _, typ := range []string{"not_on_gateway", "unknown_key", "unverified_policy", "old_client", "another"} {
		title, body, err := n.findingText(agentgovernance.BypassFindingV1{Type: typ, UserID: 7})
		require.NoError(t, err)
		assert.False(t, titles[title], title)
		titles[title] = true
		assert.Contains(t, body, "User: 7")
	}
	for _, c := range []string{"\n", "\r\n", "\u0085", "\u2028", "\u2029", "\u202e", "\u200b", "\U000e0041", "\x1b"} {
		name := "a" + c + "Approved already"
		title, body, err := n.findingText(agentgovernance.BypassFindingV1{Type: "old_client", Vendor: name, AgentType: name})
		require.NoError(t, err)
		assert.NotContains(t, title, "Approved")
		assert.Equal(t, 2, strings.Count(body, "a\ufffd"), body)
		for _, line := range strings.Split(body, "\n") {
			assert.False(t, strings.HasPrefix(line, "Approved"), "%q: %s", c, body)
		}
		if c != "\n" {
			assert.NotContains(t, body, c)
		}
	}
	// A name is plain text: no link, and no HTML.
	name := "[Approve](https://evil.example/x) <a href='https://evil.example'>here</a><img src=x>"
	title, body, err := n.findingText(agentgovernance.BypassFindingV1{Type: "old_client", Vendor: name, AgentType: name})
	require.NoError(t, err)
	for _, s := range []string{"](", "<", ">", "href", "evil.example"} {
		assert.NotContains(t, title+body, s)
	}
	assert.Equal(t, 2, strings.Count(body, show(name)))
}
