package spendanomaly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/go-mail/mail"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// people are the users of the notification tests.
type people struct {
	admin, admin2, mutedAdmin, disabledAdmin, serviceAdmin uint
	owner, teamOwner, member, optedOut                     uint
	app, teamApp, optedOutApp, team                        uint
}

func addUser(t *testing.T, db *gorm.DB, name string, u models.User) uint {
	t.Helper()
	u.Email, u.Name = name+"@example.com", name
	require.NoError(t, db.Create(&u).Error)
	return u.ID
}

// seedPeople: two admins who receive notifications, three who do not (opted
// out of admin notifications, disabled, a service account), an App owner,
// a Team with an owner and a plain member, Apps inside and outside it, and
// an App whose owner turned email off.
func seedPeople(t *testing.T, db *gorm.DB) people {
	t.Helper()
	var p people
	p.admin = addUser(t, db, "admin", models.User{IsAdmin: true, NotificationsEnabled: true})
	p.admin2 = addUser(t, db, "admin2", models.User{IsAdmin: true, NotificationsEnabled: true})
	p.mutedAdmin = addUser(t, db, "muted", models.User{IsAdmin: true})
	p.disabledAdmin = addUser(t, db, "disabled", models.User{IsAdmin: true, NotificationsEnabled: true, Disabled: true})
	p.serviceAdmin = addUser(t, db, "service", models.User{IsAdmin: true, NotificationsEnabled: true, AccountType: models.AccountTypeService})
	p.owner = addUser(t, db, "owner", models.User{})
	p.teamOwner = addUser(t, db, "teamowner", models.User{})
	p.member = addUser(t, db, "member", models.User{})
	p.optedOut = addUser(t, db, "optedout", models.User{})
	require.NoError(t, db.Model(&models.User{}).Where("id = ?", p.optedOut).Update("email_notifications_enabled", false).Error)

	team := models.Group{Name: "Data team"}
	require.NoError(t, db.Create(&team).Error)
	p.team = team.ID
	require.NoError(t, db.Exec("INSERT INTO group_owners (group_id, user_id) VALUES (?, ?)", team.ID, p.teamOwner).Error)
	require.NoError(t, db.Exec("INSERT INTO user_groups (group_id, user_id) VALUES (?, ?), (?, ?)", team.ID, p.teamOwner, team.ID, p.member).Error)

	newApp := func(name string, owner uint, teamID *uint) uint {
		a := models.App{Name: name, UserID: owner, TeamID: teamID}
		require.NoError(t, a.Create(db))
		return a.ID
	}
	p.app = newApp("Support bot", p.owner, nil)
	p.teamApp = newApp("Team bot", p.member, &team.ID)
	p.optedOutApp = newApp("Quiet bot", p.optedOut, nil)
	return p
}

// notificationsFor returns the user's spend anomaly records, newest last.
func notificationsFor(t *testing.T, db *gorm.DB, userID uint) []models.Notification {
	t.Helper()
	var rows []models.Notification
	require.NoError(t, db.Where("user_id = ? AND type = ?", userID, notificationType).Order("id").Find(&rows).Error)
	return rows
}

func testNotifications(t *testing.T, db *gorm.DB, mailer *notifications.TestMailer, email bool, at time.Time) *Notifications {
	t.Helper()
	ns := services.NewNotificationService(db, "studio@example.com", "smtp.example.com", 25, "u", "p", mailer)
	n, err := NewNotifications(db, ns, email)
	require.NoError(t, err)
	n.now = func() time.Time { return at }
	t.Cleanup(n.Stop)
	return n
}

// sent waits until n's email worker sent every queued email.
func sent(n *Notifications) { n.queued.Wait() }

func appEvent(id string, topic string, appID uint, name string) EventV1 {
	return EventV1{
		SchemaVersion: 1, EventID: id, AnomalyID: 42, Topic: topic, OccurredAt: t0,
		Type: TypeHourly, Status: StatusOpen,
		Scope:  EventScope{Type: ScopeApp, ID: appID, Name: name},
		Window: EventWindow{Granularity: hourWindow(t0).Granularity, Start: t0, End: t0.Add(time.Hour)},
		Metric: "cost", Currency: "USD", Expected: 2, BandUpper: 5, Actual: 12.5, Excess: 7.5,
		Severity: "high", Confidence: "normal", Driver: "volume",
		URL: "https://studio.example.com/admin/spend-anomalies/42",
	}
}

// Who is told: admins with notifications on (not disabled or service
// accounts), the App owner, and for an App in a Team the Team's owners, not
// its other members. IDs trace to the event, links fit the recipient, and
// a republished event notifies nobody twice.
func TestNotificationRecipients_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := seedPeople(t, db)
		mailer := notifications.NewTestMailer()
		n := testNotifications(t, db, mailer, true, t0.Add(2*time.Hour))
		ctx := context.Background()

		ev := appEvent("e-app", TopicOpened, p.app, "Support bot")
		require.NoError(t, n.Handle(ctx, ev))
		require.NoError(t, n.Handle(ctx, ev), "republished")
		for _, id := range []uint{p.admin, p.admin2} {
			rows := notificationsFor(t, db, id)
			require.Len(t, rows, 1)
			assert.Equal(t, "cost_anomaly:e-app:"+strconv.FormatUint(uint64(id), 10), rows[0].NotificationID)
			assert.Equal(t, "/admin/spend-anomalies/42", rows[0].Link)
			assert.Equal(t, "Spend anomaly opened: App Support bot", rows[0].Title)
			assert.Contains(t, rows[0].Content, "App Support bot spent well above its usual range.")
			assert.Contains(t, rows[0].Content, "Actual: 12.50 USD")
			assert.Contains(t, rows[0].Content, "Expected: 2.00 USD, upper bound 5.00 USD")
			assert.Contains(t, rows[0].Content, "https://studio.example.com/admin/spend-anomalies/42")
		}
		owner := notificationsFor(t, db, p.owner)
		require.Len(t, owner, 1)
		assert.Equal(t, "/portal/spend-anomalies/42", owner[0].Link)
		assert.NotContains(t, owner[0].Content, "/admin/", "owners get no admin URL")
		for _, id := range []uint{p.mutedAdmin, p.disabledAdmin, p.serviceAdmin, p.teamOwner, p.member} {
			assert.Empty(t, notificationsFor(t, db, id), "user %d", id)
		}
		sent(n)
		assert.Len(t, mailer.GetEmails(), 3, "admin, admin2 and the owner, once each")

		// An App in a Team: its owner and the Team's owners; a Team: its owners.
		require.NoError(t, n.Handle(ctx, appEvent("e-team-app", TopicOpened, p.teamApp, "Team bot")))
		team := appEvent("e-team", TopicEscalated, p.team, "Data team")
		team.Scope.Type = ScopeTeam
		require.NoError(t, n.Handle(ctx, team))
		assert.Len(t, notificationsFor(t, db, p.teamOwner), 2)
		assert.Equal(t, "/portal/spend-anomalies/42", notificationsFor(t, db, p.teamOwner)[1].Link)
		assert.Len(t, notificationsFor(t, db, p.member), 1, "the App's owner, not as a Team member")
		assert.Len(t, notificationsFor(t, db, p.admin), 3)
		assert.Equal(t, "Spend anomaly escalated: Team Data team", notificationsFor(t, db, p.admin)[2].Title)
	})
}

// A deleted App (owner unknown) still tells the admins; an owner who turned
// email off gets the in-app record only (EC-25). Without SMTP everything is
// in-app (EC-24). status_changed notifies nobody, and the administrator who
// resolved an anomaly is not told about it.
func TestNotificationPreferencesAndTopics_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := seedPeople(t, db)
		mailer := notifications.NewTestMailer()
		n := testNotifications(t, db, mailer, true, t0.Add(2*time.Hour))
		ctx := context.Background()

		require.NoError(t, n.Handle(ctx, appEvent("e-gone", TopicOpened, 9999, "Deleted bot")))
		assert.Len(t, notificationsFor(t, db, p.admin), 1)
		sent(n)
		assert.Len(t, mailer.GetEmails(), 2)

		mailer.ClearEmails()
		require.NoError(t, n.Handle(ctx, appEvent("e-quiet", TopicOpened, p.optedOutApp, "Quiet bot")))
		assert.Len(t, notificationsFor(t, db, p.optedOut), 1)
		sent(n)
		for _, e := range mailer.GetEmails() {
			assert.NotEqual(t, "optedout@example.com", e.To)
		}
		assert.Len(t, mailer.GetEmails(), 2, "the admins only")

		mailer.ClearEmails()
		inApp := testNotifications(t, db, mailer, false, t0.Add(2*time.Hour))
		require.NoError(t, inApp.Handle(ctx, appEvent("e-nosmtp", TopicOpened, p.app, "Support bot")))
		assert.Len(t, notificationsFor(t, db, p.owner), 1)
		assert.Nil(t, inApp.mail, "no email worker without SMTP")
		assert.Empty(t, mailer.GetEmails())

		changed := appEvent("e-ack", TopicStatusChanged, p.app, "Support bot")
		require.NoError(t, n.Handle(ctx, changed))
		assert.Len(t, notificationsFor(t, db, p.owner), 1, "status_changed notifies nobody")

		resolved := appEvent("e-res", TopicResolved, p.app, "Support bot")
		resolved.Status, resolved.ResolveReason = StatusResolved, ResolveManual
		resolved.Change = &EventChange{Action: ActionResolved, ActorID: p.admin, Reason: "known batch job"}
		require.NoError(t, n.Handle(ctx, resolved))
		assert.Len(t, notificationsFor(t, db, p.admin), 3, "the actor is not told")
		got := notificationsFor(t, db, p.admin2)
		last := got[len(got)-1]
		assert.Equal(t, "Spend anomaly resolved: App Support bot", last.Title)
		assert.Contains(t, last.Content, "Resolved: by an administrator")
		assert.Contains(t, last.Content, "Note: known batch job")
	})
}

// 50 Apps breaching in one run: each admin gets 10 notifications and one
// summary counting the other 40, also when the events are published again
// (AC9, EC-26). The next hour starts a new count.
func TestNotificationCap_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		p := seedPeople(t, db)
		s, _ := newTestStore(db)
		ctx := context.Background()
		var cands []Candidate
		for i := 0; i < 50; i++ {
			cands = append(cands, breach(Scope{Type: ScopeApp, ID: uint(1000 + i), Name: fmt.Sprintf("bot %d", i)}, TypeHourly, hourWindow(t0), 10000))
		}
		require.NoError(t, s.Apply(ctx, hourly(t0, cands)))

		at := t0.Add(2 * time.Hour)
		n := testNotifications(t, db, notifications.NewTestMailer(), false, at)
		bus := &fakePublisher{}
		clk := &testClock{t: at}
		o := newTestOutbox(db, SubscribedPublisher{Subscribers: []Subscriber{n}, Next: bus}, clk)
		published, err := o.PublishPending(ctx)
		require.NoError(t, err)
		assert.Equal(t, 50, published)

		check := func() {
			t.Helper()
			for _, id := range []uint{p.admin, p.admin2} {
				rows := notificationsFor(t, db, id)
				require.Len(t, rows, 11)
				var summaries int
				for _, r := range rows {
					if strings.HasPrefix(r.NotificationID, "cost_anomaly_summary:") {
						summaries++
						assert.Equal(t, fmt.Sprintf("cost_anomaly_summary:%d:%s", id, at.Format("2006010215")), r.NotificationID)
						assert.True(t, strings.HasPrefix(r.Content, "40 more spend anomalies since 16:00 UTC."), r.Content)
						assert.Equal(t, "/admin/spend-anomalies", r.Link)
					}
				}
				assert.Equal(t, 1, summaries)
			}
		}
		check()

		// A crash republishes every event: nothing new, the count stays.
		require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("1 = 1").Update("published_at", nil).Error)
		_, err = o.PublishPending(ctx)
		require.NoError(t, err)
		check()

		// The next hour starts a new count.
		n.now = func() time.Time { return at.Add(time.Hour) }
		require.NoError(t, n.Handle(ctx, appEvent("e-next", TopicOpened, p.app, "Support bot")))
		assert.Len(t, notificationsFor(t, db, p.admin), 12)
	})
}

// failingSubscriber fails while down returns true.
type failingSubscriber struct {
	down  func() bool
	calls int
}

func (f *failingSubscriber) Handle(context.Context, EventV1) error {
	f.calls++
	if f.down() {
		return errors.New("notifications unavailable")
	}
	return nil
}

// A failing subscriber holds the event in the outbox: it is not put on the
// bus, and the next pass handles and publishes it.
func TestSubscribedPublisherHoldsTheEventOnFailure_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		ctx := context.Background()
		rows := writeEvents(t, s, db, 1)
		down := true
		sub := &failingSubscriber{down: func() bool { return down }}
		bus := &fakePublisher{}
		o := newTestOutbox(db, SubscribedPublisher{Subscribers: []Subscriber{sub}, Next: bus}, clk)

		_, err := o.PublishPending(ctx)
		require.Error(t, err)
		assert.Empty(t, bus.ids())
		down = false
		n, err := o.PublishPending(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, []string{rows[0].EventID}, bus.ids())
		assert.Equal(t, 2, sub.calls)

		bad := SubscribedPublisher{Subscribers: []Subscriber{sub}, Next: bus}
		require.Error(t, bad.Publish(ctx, eventbridge.Event{ID: "x", Payload: []byte("not json")}))
	})
}

// The labels of every scope, window, metric and resolve reason.
func TestNotificationLabels(t *testing.T) {
	assert.Equal(t, "The installation", scopeLabel(EventScope{Type: ScopeOrg}))
	assert.Equal(t, "LLM 3", scopeLabel(EventScope{Type: ScopeLLM, ID: 3}))
	day := EventWindow{Granularity: "day", Start: t0.Truncate(24 * time.Hour)}
	assert.Equal(t, "2026-12-07 (UTC)", windowLabel(day))
	day.EarlySignal = true
	assert.Equal(t, "2026-12-07 (UTC), projected before the day ended", windowLabel(day))
	assert.Equal(t, "1200 tokens", amount("tokens", 1200, "USD"))
	assert.Equal(t, "7 requests", amount("requests", 7, "USD"))
	for reason, want := range map[ResolveReason]string{
		ResolveBackInBand:       "spend is back within its usual range",
		ResolveProjectionNotMet: "the day ended within its usual range",
		ResolveScopeRemoved:     "the scope was deleted",
		ResolveEditionChanged:   "Team anomalies need an Enterprise license",
		"other":                 "other",
	} {
		assert.Equal(t, want, resolveLabel(EventV1{ResolveReason: reason}))
	}

	ev := appEvent("e", TopicOpened, 7, "Support bot")
	ev.Window = EventWindow{Granularity: "day", Start: day.Start, EarlySignal: true}
	projected := 30.0
	ev.Projected = &projected
	n, err := NewNotifications(nil, nil, false)
	require.NoError(t, err)
	body, err := n.body(ev, false)
	require.NoError(t, err)
	assert.Contains(t, body, "App Support bot is on track to spend well above its usual range today.")
	assert.Contains(t, body, "(projected for the day: 30.00 USD)")
	ev.Topic = TopicEscalated
	assert.Equal(t, "App Support bot is spending even further above its usual range.", headline(ev))
}

// A deployment's own template that does not parse is refused at start.
func TestNotificationTemplateMustParse(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "templates"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "templates", notificationTemplate), []byte("{{.Headline"), 0o600))
	t.Chdir(dir)
	_, err := NewNotifications(nil, nil, false)
	require.ErrorContains(t, err, "parse spend_anomaly.tmpl")
}

// publishedEvents records what reaches the bus.
type publishedEvents struct {
	mu  sync.Mutex
	ids []string
}

func (p *publishedEvents) Publish(_ context.Context, e eventbridge.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ids = append(p.ids, e.ID)
	return nil
}

// An SMTP server that accepts connections and never greets blocks a send
// with no timeout. The publisher goes on: every event is recorded in-app
// and published, the stuck email holds only the email worker, and the
// emails past the queue are dropped.
func TestNotificationEmailNeverBlocksThePublisher(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	p := seedPeople(t, db)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var conns sync.WaitGroup
	t.Cleanup(func() { ln.Close(); conns.Wait() })
	accepted := make(chan struct{}, 64)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			accepted <- struct{}{}
			go func() { // never greets; closed when the test ends
				defer conns.Done()
				<-t.Context().Done()
				c.Close()
			}()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	dialer := mail.NewDialer("127.0.0.1", addr.Port, "u", "p")
	ns := services.NewNotificationService(db, "studio@example.com", "127.0.0.1", addr.Port, "u", "p", dialer)
	n, err := newNotifications(db, ns, true, 2, 200*time.Millisecond)
	require.NoError(t, err)
	n.now = func() time.Time { return t0.Add(2 * time.Hour) }
	t.Cleanup(n.Stop)

	bus := &publishedEvents{}
	pub := SubscribedPublisher{Subscribers: []Subscriber{n}, Next: bus}
	done := make(chan error, 1)
	go func() {
		for i := range 5 {
			ev := appEvent(fmt.Sprintf("e-hang-%d", i), TopicOpened, p.app, "Support bot")
			payload, err := json.Marshal(ev)
			if err != nil {
				done <- err
				return
			}
			if err := pub.Publish(context.Background(), eventbridge.Event{ID: ev.EventID, Topic: ev.Topic, Payload: payload}); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the publisher waited for the SMTP server")
	}
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the email worker never dialled the SMTP server")
	}
	// The worker gives up on the stuck send after its timeout and drops the
	// rest while that send is still running: the queue drains.
	drained := make(chan struct{})
	go func() { sent(n); close(drained) }()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("the email worker is stuck on the SMTP server")
	}
	bus.mu.Lock()
	assert.Len(t, bus.ids, 5, "every event was published")
	bus.mu.Unlock()
	assert.Len(t, notificationsFor(t, db, p.admin), 5, "the in-app records are written")
	assert.Len(t, notificationsFor(t, db, p.owner), 5)
}

// The body shows the event's cost amounts as the payload carries them, in
// currency units: an anomaly stored as cost ×10000 reads in USD.
func TestNotificationBodyAmountsFromPayload(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, _ := newTestStore(db)
	require.NoError(t, s.Apply(context.Background(), hourly(t0, []Candidate{breach(app7, TypeHourly, hourWindow(t0), 10000)})))
	ev := decode(t, outbox(t, db)[0])
	n, err := NewNotifications(nil, nil, false)
	require.NoError(t, err)
	body, err := n.body(ev, true)
	require.NoError(t, err)
	assert.Contains(t, body, "Actual: 1.20 USD")
	assert.Contains(t, body, "Expected: 0.20 USD, upper bound 1.20 USD")
}
