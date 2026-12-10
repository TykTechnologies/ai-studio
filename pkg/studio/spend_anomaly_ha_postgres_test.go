//go:build !enterprise

package studio

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/trafficgen"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// spendPeerEnv makes TestHelperSpendAnomalyPeer run a Studio replica with
// spend anomaly detection: one Studio runs per process, so each replica of
// the HA test is a child test binary.
const spendPeerEnv = "STUDIO_TEST_SPEND_ANOMALY_PEER"

// Two Studio replicas on one Postgres database, both evaluating every
// window of a 6-hour spike at the same instants, give one anomaly, one set
// of events (each published once, by the leader, and relayed to the other
// replica) and one set of notifications. When the leader dies the other
// replica takes over and publishes the rest once, with no duplicates
// (TAS-64 AC11, EC-29).
func TestSpendAnomalyTwoReplicas_Postgres(t *testing.T) {
	dsn := schemaTestDSN(t)
	schema := fmt.Sprintf("studio_spend_ha_%d", time.Now().UnixNano())
	dropSchemaAfter(t, dsn, schema)
	db := openSchema(t, dsn, schema)
	opts := newTestOptions(t)
	opts.DB = db
	stopStudio(t, newWithin(t, opts, 2*time.Minute))

	admin := models.User{Email: "ha-admin@example.com", Name: "Admin", IsAdmin: true, NotificationsEnabled: true}
	require.NoError(t, db.Create(&admin).Error)
	ds, err := trafficgen.Generate("loop", trafficgen.Options{Seed: 1,
		Start: time.Now().UTC().Truncate(24 * time.Hour).Add(-time.Duration(trafficgen.DefaultDays+3) * 24 * time.Hour)})
	require.NoError(t, err)
	_, err = trafficgen.WriteDB(context.Background(), db, ds, 0)
	require.NoError(t, err)

	first := startSpendPeer(t, dsn, schema, "replica-a")
	first.waitLeader(t, time.Minute)
	second := startSpendPeer(t, dsn, schema, "replica-b")
	require.Eventually(t, func() bool {
		var st models.SpendAnomalyState
		return db.First(&st, models.SpendAnomalyStateID).Error == nil && st.BackfillDoneAt != nil
	}, time.Minute, 100*time.Millisecond, "the leader rolls the history up")

	// Both replicas evaluate each instant at once.
	runBoth := func(at time.Time, peers ...*spendPeer) {
		for _, p := range peers {
			p.send(t, "run %d", at.UnixNano())
		}
		for _, p := range peers {
			p.expect(t, "PEER RAN", time.Minute)
		}
	}
	for _, at := range ds.EvaluateAt {
		runBoth(at, first, second)
	}
	published := func(want int) {
		t.Helper()
		require.Eventually(t, func() bool {
			var pending, all int64
			require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("published_at IS NULL").Count(&pending).Error)
			require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Count(&all).Error)
			return pending == 0 && all >= int64(want)
		}, 2*time.Minute, 100*time.Millisecond, "every event is published")
	}
	published(1)
	opened := outboxRows(t, db)
	require.Equal(t, spendanomaly.TopicOpened, opened[0].Topic)
	for _, r := range opened {
		first.waitEvent(t, r.EventID, false)
		second.waitEvent(t, r.EventID, true)
	}

	// The leader dies without handing the lease back; the other replica
	// takes over and evaluates the quiet hours after the spike, through the
	// daily run of the spike's day: the anomaly resolves once the day's
	// projection is back in band too.
	first.kill(t)
	second.waitLeader(t, 3*time.Minute)
	for h := 1; h <= 18; h++ {
		runBoth(ds.EventEnd.Add(time.Duration(h)*time.Hour+spendanomaly.EvalGrace), second)
	}
	// The spike's instants again: nothing new.
	for _, at := range ds.EvaluateAt {
		runBoth(at, second)
	}
	published(2)

	var apps []models.SpendAnomaly
	require.NoError(t, db.Where("scope_type = ?", "app").Find(&apps).Error)
	require.Len(t, apps, 1, "one anomaly")
	rows := outboxRows(t, db)
	topics := map[string]int{}
	for _, r := range rows {
		if r.AnomalyID == apps[0].ID {
			topics[r.Topic]++
		}
	}
	assert.Equal(t, 1, topics[spendanomaly.TopicOpened], "%v", topics)
	assert.LessOrEqual(t, topics[spendanomaly.TopicEscalated], 1, "%v", topics)
	assert.Equal(t, 1, topics[spendanomaly.TopicResolved], "%v", topics)

	// Each event went on a bus once, as the publishing replica's own event;
	// the rest of what the replicas saw were relayed copies.
	notified := 0
	for _, r := range rows {
		local := first.local(r.EventID) + second.local(r.EventID)
		assert.Equal(t, 1, local, "event %s (%s) published once", r.EventID, r.Topic)
		if r.Topic != spendanomaly.TopicStatusChanged {
			notified++
			var n int64
			require.NoError(t, db.Model(&models.Notification{}).
				Where("notification_id = ?", "cost_anomaly:"+r.EventID+":"+strconv.FormatUint(uint64(admin.ID), 10)).Count(&n).Error)
			assert.Equal(t, int64(1), n, "event %s (%s) notified once", r.EventID, r.Topic)
		}
	}
	for _, r := range rows[len(opened):] {
		assert.Equal(t, 1, second.local(r.EventID), "the new leader published %s (%s)", r.EventID, r.Topic)
	}
	var total int64
	require.NoError(t, db.Model(&models.Notification{}).Where("user_id = ? AND notification_id LIKE ?", admin.ID, "cost_anomaly:%").Count(&total).Error)
	assert.Equal(t, int64(notified), total, "one notification per event")
}

// outboxRows are the outbox's events in publishing order.
func outboxRows(t *testing.T, db *gorm.DB) []models.SpendAnomalyOutbox {
	t.Helper()
	var rows []models.SpendAnomalyOutbox
	require.NoError(t, db.Order("created_at, event_id").Find(&rows).Error)
	return rows
}

// spendPeer is a Studio replica with spend anomaly detection (harness mode:
// runs only on request) in a child process. It reports every cost.anomaly.*
// event its bus carries.
type spendPeer struct {
	node   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	stderr *bytes.Buffer
	exited chan struct{}

	mu sync.Mutex
	// events counts the events seen by ID, as the replica's own (local)
	// or relayed from the other.
	events map[string]map[bool]int
}

func startSpendPeer(t *testing.T, dsn, schema, node string) *spendPeer {
	t.Helper()
	p := &spendPeer{node: node, lines: make(chan string, 256), stderr: &bytes.Buffer{},
		exited: make(chan struct{}), events: map[string]map[bool]int{}}
	p.cmd = exec.Command(os.Args[0], "-test.run=^TestHelperSpendAnomalyPeer$", "-test.count=1")
	p.cmd.Env = append(os.Environ(), spendPeerEnv+"=1", "PEER_DSN="+dsn, "PEER_SCHEMA="+schema, "PEER_NODE="+node)
	p.cmd.Stderr = &lockedWriter{w: p.stderr}
	var err error
	p.stdin, err = p.cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := p.cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, p.cmd.Start())
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if f := strings.Fields(line); len(f) == 4 && f[0] == "PEER" && f[1] == "EVENT" {
				p.mu.Lock()
				if p.events[f[2]] == nil {
					p.events[f[2]] = map[bool]int{}
				}
				p.events[f[2]][f[3] == "relayed"]++
				p.mu.Unlock()
				continue
			}
			if strings.HasPrefix(line, "PEER ") {
				p.lines <- line
			}
		}
		close(p.lines)
	}()
	go func() {
		_ = p.cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		p.stdin.Close()
		select {
		case <-p.exited:
		case <-time.After(30 * time.Second):
			_ = p.cmd.Process.Kill()
			<-p.exited
		}
		if t.Failed() {
			t.Logf("%s stderr:\n%s", node, p.stderr.String())
		}
	})
	p.expect(t, "PEER READY", 3*time.Minute)
	return p
}

func (p *spendPeer) send(t *testing.T, format string, args ...any) {
	t.Helper()
	_, err := fmt.Fprintf(p.stdin, format+"\n", args...)
	require.NoError(t, err)
}

func (p *spendPeer) expect(t *testing.T, want string, d time.Duration) {
	t.Helper()
	p.expectWithin(t, want, d, nil)
}

// expectWithin waits for the line want, calling again (when set) on every
// other line it reads.
func (p *spendPeer) expectWithin(t *testing.T, want string, d time.Duration, again func()) {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				t.Fatalf("%s exited before %q", p.node, want)
			}
			if strings.HasPrefix(line, "PEER ERR") {
				t.Fatalf("%s: %s", p.node, line)
			}
			if line == want {
				return
			}
			if again != nil {
				time.Sleep(time.Second)
				again()
			}
		case <-timeout:
			t.Fatalf("%s: no %q within %s", p.node, want, d)
		}
	}
}

// waitLeader waits for the replica to hold the leader lease.
func (p *spendPeer) waitLeader(t *testing.T, d time.Duration) {
	t.Helper()
	p.send(t, "leader")
	p.expectWithin(t, "PEER LEADER true", d, func() { p.send(t, "leader") })
}

// local is how many times the replica's bus carried event id as its own.
func (p *spendPeer) local(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.events[id][false]
}

// waitEvent waits for the replica's bus to carry event id, as its own or
// relayed.
func (p *spendPeer) waitEvent(t *testing.T, id string, relayed bool) {
	t.Helper()
	require.Eventually(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.events[id][relayed] > 0
	}, time.Minute, 50*time.Millisecond, "%s: event %s (relayed %t)", p.node, id, relayed)
}

// kill ends the replica at once: no shutdown, the lease is not handed back.
func (p *spendPeer) kill(t *testing.T) {
	t.Helper()
	require.NoError(t, p.cmd.Process.Kill())
	<-p.exited
}

// TestHelperSpendAnomalyPeer is not a test of its own: startSpendPeer runs it
// in a child process as one replica of TestSpendAnomalyTwoReplicas_Postgres.
// It reads commands on stdin ("run <unix nanos>", "leader") until stdin
// closes, then stops.
func TestHelperSpendAnomalyPeer(t *testing.T) {
	if os.Getenv(spendPeerEnv) == "" {
		t.Skip("runs only as a replica of TestSpendAnomalyTwoReplicas_Postgres")
	}
	opts := newTestOptions(t)
	opts.DB = openSchema(t, os.Getenv("PEER_DSN"), os.Getenv("PEER_SCHEMA"))
	opts.NodeID = os.Getenv("PEER_NODE")
	opts.Config.LogLevel = "warn"
	opts.Config.SpendAnomalies.Enabled = true
	opts.Config.SpendAnomalies.Notifications = true
	opts.Config.SpendAnomalies.TestHarness = true
	s, err := New(opts)
	if err != nil {
		fmt.Println("PEER ERR", err)
		t.Fatal(err)
	}
	var out sync.Mutex
	say := func(format string, args ...any) {
		out.Lock()
		defer out.Unlock()
		fmt.Printf(format+"\n", args...)
	}
	sub := s.service.EventBus.SubscribeAll(func(ev eventbridge.Event) {
		if strings.HasPrefix(ev.Topic, spendanomaly.TopicPrefix) {
			kind := "local"
			if ev.RelayedFrom != "" {
				kind = "relayed"
			}
			say("PEER EVENT %s %s", ev.ID, kind)
		}
	})
	defer s.service.EventBus.Unsubscribe(sub)
	say("PEER READY")

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) == 1 && f[0] == "leader":
			say("PEER LEADER %t", replicas.IsLeader())
		case len(f) == 2 && f[0] == "run":
			nanos, err := strconv.ParseInt(f[1], 10, 64)
			if err == nil {
				_, err = s.spendAnomalies.detection.evaluator.RunAt(context.Background(), time.Unix(0, nanos).UTC())
			}
			if err != nil {
				say("PEER ERR run: %v", err)
				continue
			}
			say("PEER RAN")
		}
	}
	stopStudio(t, s)
}
