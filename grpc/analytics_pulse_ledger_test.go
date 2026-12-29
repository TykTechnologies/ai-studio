package grpc

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/wire"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type leading struct{}

func (leading) IsLeader() bool          { return true }
func (leading) OnLeading(func()) func() { return func() {} }

// ledgerReplicas are two control planes on one database, which on Postgres has
// today's partitions.
func ledgerReplicas(t *testing.T, e pgtest.Engine, db *gorm.DB) (a, b *ControlServer) {
	t.Helper()
	if e == pgtest.Postgres {
		m, err := partition.New(db, leading{})
		require.NoError(t, err)
		for _, table := range []string{"ledger_calls", "ledger_blocks"} {
			require.NoError(t, m.Register(partition.Table{Name: table, Granularity: partition.Day,
				Retention: func(context.Context) (int, error) { return 7, nil }}))
		}
		require.NoError(t, m.Pass(context.Background()))
	}
	seedGlobalPulseObjects(t, db)
	require.NoError(t, db.Create(&models.LedgerSettings{ID: 1, Enabled: true, RetentionDays: 7}).Error)
	return pulseReplicas(t, db)
}

func wireCall(requestID string, at time.Time, blocks int) *pb.LedgerCallProto {
	h := []byte(strings.Repeat("h", 16))
	id, _ := uuid.NewV7()
	c := &models.LedgerCall{
		CallID: id[:], CalledAt: at, RequestID: requestID, AppID: 1, SessionID: "s", LLMID: 1, Vendor: "anthropic", Model: "m",
		WireFormat: contextledger.FormatAnthropic, FPVersion: contextledger.FPVersion, KeyID: 1, TaxonomyVersionID: 1,
		Delta: contextledger.DeltaFirst, StaticCallID: id[:], MessageBlocks: blocks,
		StaticSet: h, StaticDigest: h, ChainHash: h, SettingsDigest: h, UncachedTokens: 10, OutputTokens: 5,
	}
	rows := make([]*models.LedgerBlock, blocks)
	for i := range rows {
		rows[i] = &models.LedgerBlock{Part: contextledger.PartInput, Ordinal: i, Kind: contextledger.KindText, Role: contextledger.RoleUser,
			Fingerprint: h, ChainHash: h, Bytes: 4, Tokens: 1, CategoryID: contextledger.CategoryUserInput, Source: contextledger.SourceRule}
	}
	return wire.ToProto(&wire.Call{Call: c, Blocks: rows})
}

func countLedger(t *testing.T, db *gorm.DB) (calls, blocks int64) {
	t.Helper()
	require.NoError(t, db.Model(&models.LedgerCall{}).Count(&calls).Error)
	require.NoError(t, db.Model(&models.LedgerBlock{}).Count(&blocks).Error)
	return calls, blocks
}

// A pulse's ledger calls are stored with it, once, whichever replica gets it
// again. One the ledger cannot take, or of an App or LLM outside the edge's
// namespace, is left out, and the rest of the pulse is stored all the same.
// Community Edition stores none.
func TestSendAnalyticsPulse_ContextLedger_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a, b := ledgerReplicas(t, e, db)
		const gatewayID = "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1b"
		now := time.Now().UTC().Truncate(time.Microsecond)
		for _, table := range []string{"apps", "llms"} {
			require.NoError(t, db.Exec("INSERT INTO "+table+" (id, name, namespace) VALUES (2000, 'other', 'other')").Error)
		}
		pulse := func() *pb.AnalyticsPulse {
			p := batchPulse("boot-1", 1)
			p.AnalyticsEvents[0].GatewayRequestId = gatewayID
			long := wireCall("long", now, 1)
			long.SessionId = strings.Repeat("s", 300)
			p.LedgerCalls = []*pb.LedgerCallProto{wireCall(gatewayID, now, 2), long, wireCall("gw-2", now, 1)}
			otherApp, otherLLM := wireCall("other-app", now, 1), wireCall("other-llm", now, 1)
			otherApp.AppId, otherLLM.LlmId = 2000, 2000
			p.LedgerCalls = append(p.LedgerCalls, otherApp, otherLLM)
			if e == pgtest.Postgres {
				p.LedgerCalls = append(p.LedgerCalls, wireCall("no-partition", now.AddDate(0, 0, -40), 1))
			}
			return p
		}
		_, err := a.SendAnalyticsPulse(requestCtx("test"), pulse())
		require.NoError(t, err)
		_, err = b.SendAnalyticsPulse(requestCtx("test"), pulse())
		require.NoError(t, err)
		require.Equal(t, onePulseStored, countPulseStored(t, db))
		calls, blocks := countLedger(t, db)
		if !config.IsEnterprise() {
			assert.Zero(t, calls+blocks)
			return
		}
		assert.EqualValues(t, 2, calls)
		assert.EqualValues(t, 3, blocks)
		var row models.LedgerCall
		require.NoError(t, db.Raw(`SELECT l.* FROM ledger_calls l JOIN llm_chat_records r ON r.request_id = l.request_id AND r.llm_id = l.llm_id`).Scan(&row).Error)
		assert.Equal(t, gatewayID, row.RequestID, "it finds its chat record")
		assert.Equal(t, "edge-1", row.EdgeID)

		// Without an identity a pulse could be stored twice, so its rows are not.
		p := pulse()
		p.BootId = ""
		_, err = a.SendAnalyticsPulse(requestCtx("test"), p)
		require.NoError(t, err)
		calls, _ = countLedger(t, db)
		assert.EqualValues(t, 2, calls)

		// Nor are those that arrive after the ledger was turned off.
		require.NoError(t, db.Model(&models.LedgerSettings{}).Where("id = 1").Update("enabled", false).Error)
		_, err = a.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot-1",
			SequenceNumber: 2, LedgerCalls: []*pb.LedgerCallProto{wireCall("off", now, 1)}})
		require.NoError(t, err)
		calls, _ = countLedger(t, db)
		assert.EqualValues(t, 2, calls)

		// While the hub can't tell whether it is on, the edge keeps the pulse.
		require.NoError(t, db.Migrator().DropTable(&models.LedgerSettings{}))
		_, err = a.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot-1",
			SequenceNumber: 3, LedgerCalls: []*pb.LedgerCallProto{wireCall("unknown", now, 1)}})
		assert.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
	})
}

// A call counts for the dictionary of the edge's namespace, also one of a global
// App to a global LLM.
func TestSendAnalyticsPulse_ContextLedgerNamespace_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the ledger is Enterprise only")
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		hub, _ := ledgerReplicas(t, e, db)
		for i, namespace := range []string{models.DefaultNamespace, "test"} {
			p := &pb.AnalyticsPulse{EdgeId: "edge-" + namespace, EdgeNamespace: namespace, BootId: "boot-1", SequenceNumber: uint64(i + 1),
				LedgerCalls: []*pb.LedgerCallProto{wireCall(namespace, time.Now().UTC().Truncate(time.Microsecond), 1)}}
			_, err := hub.SendAnalyticsPulse(requestCtx(namespace), p)
			require.NoError(t, err)
			var row models.LedgerCall
			require.NoError(t, db.Take(&row, "request_id = ?", namespace).Error)
			var global int64
			require.NoError(t, db.Raw(`SELECT (SELECT COUNT(*) FROM apps WHERE id = ? AND namespace = '') + (SELECT COUNT(*) FROM llms WHERE id = ? AND namespace = '')`,
				row.AppID, row.LLMID).Scan(&global).Error)
			require.EqualValues(t, 2, global)
			require.NotNil(t, row.EdgeNamespace)
			assert.Equal(t, namespace, *row.EdgeNamespace)
		}
	})
}

// A block keeps its decision model when that is global or in the edge's
// namespace. Otherwise the model is cleared, and the call is stored.
func TestSendAnalyticsPulse_ContextLedgerDecisionModel_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is an Enterprise feature")
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a, _ := ledgerReplicas(t, e, db)
		require.NoError(t, db.Exec("INSERT INTO llms (id, name, namespace) VALUES (2000, 'other', 'other'), (2001, 'own', 'test')").Error)
		c := wireCall("gw", time.Now(), 5)
		for i, id := range []uint32{1, 2001, 2000, 9999} { // global, own, another namespace's, none; the fifth names no model
			c.Blocks[i].ClassifierLlmId = &id
		}
		_, err := a.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot-1",
			SequenceNumber: 1, LedgerCalls: []*pb.LedgerCallProto{c}})
		require.NoError(t, err)
		calls, _ := countLedger(t, db)
		require.EqualValues(t, 1, calls)
		var blocks []models.LedgerBlock
		require.NoError(t, db.Order("ordinal").Find(&blocks).Error)
		var got []uint
		for _, b := range blocks {
			if b.ClassifierLLMID == nil {
				got = append(got, 0)
				continue
			}
			got = append(got, *b.ClassifierLLMID)
		}
		assert.Equal(t, []uint{1, 2001, 0, 0, 0}, got)
	})
}

// When the ledger's tables can't take a pulse for a reason other than its data,
// the edge is told to send it again, and the repeat is stored. Usage pulses are
// stored meanwhile.
func TestSendAnalyticsPulse_ContextLedgerNotStored_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is an Enterprise feature")
	}
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	a, _ := ledgerReplicas(t, pgtest.Postgres, db)
	ledger := func() *pb.AnalyticsPulse {
		return &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot-1",
			SequenceNumber: 1, LedgerCalls: []*pb.LedgerCallProto{wireCall("gw", time.Now(), 2)}}
	}
	require.NoError(t, db.Exec("ALTER TABLE ledger_blocks RENAME TO away").Error)
	_, err := a.SendAnalyticsPulse(requestCtx("test"), ledger())
	assert.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
	_, err = a.SendAnalyticsPulse(requestCtx("test"), batchPulse("boot-1", 2))
	require.NoError(t, err)
	assert.Equal(t, onePulseStored, countPulseStored(t, db))
	require.NoError(t, db.Exec("ALTER TABLE away RENAME TO ledger_blocks").Error)
	calls, blocks := countLedger(t, db)
	assert.Zero(t, calls+blocks)
	_, err = a.SendAnalyticsPulse(requestCtx("test"), ledger())
	require.NoError(t, err)
	calls, blocks = countLedger(t, db)
	assert.EqualValues(t, []int64{1, 2}, []int64{calls, blocks})
}

// An edge sends each batch to both replicas at once; each is stored once.
func TestSendAnalyticsPulse_ContextLedgerTwoReplicas_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is an Enterprise feature")
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a, b := ledgerReplicas(t, e, db)
		const batches, perBatch = 10, 20
		var wg sync.WaitGroup
		for seq := range batches {
			pulse := &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot", SequenceNumber: uint64(seq + 1), PulseTimestamp: timestamppb.Now()}
			for i := range perBatch {
				pulse.LedgerCalls = append(pulse.LedgerCalls, wireCall(fmt.Sprint(seq, "-", i), time.Now(), 3))
			}
			for _, hub := range []*ControlServer{a, b} {
				copied := &pb.AnalyticsPulse{EdgeId: pulse.EdgeId, EdgeNamespace: pulse.EdgeNamespace, BootId: pulse.BootId,
					SequenceNumber: pulse.SequenceNumber, LedgerCalls: append([]*pb.LedgerCallProto(nil), pulse.LedgerCalls...)}
				wg.Add(1)
				go func() {
					defer wg.Done()
					for range 20 { // as the edge does until it is acknowledged
						if _, err := hub.SendAnalyticsPulse(requestCtx("test"), copied); err == nil {
							return
						}
					}
					t.Error("not acknowledged")
				}()
			}
		}
		wg.Wait()
		calls, blocks := countLedger(t, db)
		assert.EqualValues(t, batches*perBatch, calls)
		assert.EqualValues(t, batches*perBatch*3, blocks)
	})
}

// TestLedgerIngestThroughput measures what one replica stores, against the 800
// calls/s of the design's peak at twice the load. It runs on demand:
// LEDGER_THROUGHPUT=1 with a Postgres.
func TestLedgerIngestThroughput_Postgres(t *testing.T) {
	if os.Getenv("LEDGER_THROUGHPUT") == "" || !config.IsEnterprise() {
		t.Skip("LEDGER_THROUGHPUT is not set, or not an Enterprise build")
	}
	db := pgtest.OpenPostgres(t, pgtest.MaxConns)
	a, _ := ledgerReplicas(t, pgtest.Postgres, db)
	const senders, pulses, perPulse = 4, 10, 500
	all := make([][]*pb.AnalyticsPulse, senders)
	for s := range all {
		for seq := range pulses {
			p := &pb.AnalyticsPulse{EdgeId: fmt.Sprint("edge-", s), EdgeNamespace: "test", BootId: "boot", SequenceNumber: uint64(seq + 1)}
			for i := range perPulse {
				p.LedgerCalls = append(p.LedgerCalls, wireCall(fmt.Sprint(s, seq, i), time.Now(), 6))
			}
			all[s] = append(all[s], p)
		}
	}
	start := time.Now()
	var wg sync.WaitGroup
	for _, batch := range all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, p := range batch {
				_, err := a.SendAnalyticsPulse(requestCtx("test"), p)
				assert.NoError(t, err)
			}
		}()
	}
	wg.Wait()
	calls, _ := countLedger(t, db)
	require.EqualValues(t, senders*pulses*perPulse, calls)
	rate := float64(calls) / time.Since(start).Seconds()
	t.Logf("%.0f calls/s, %.0f rows/s", rate, rate*7)
	assert.Greater(t, rate, 800.0)
}

// Two edges report a changed definition of an approved tool to two replicas: one
// alert, with both sessions, also when a pulse comes twice. Calls of an older
// edge, without definitions, are stored as before.
func TestSendAnalyticsPulse_ToolDefinitions_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is Enterprise")
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a, b := ledgerReplicas(t, e, db)
		now := time.Now().UTC().Truncate(time.Microsecond)
		send := func(s *ControlServer, seq uint64, session, version string) {
			t.Helper()
			c := wireCall("gw-"+session, now, 1)
			c.SessionId = session
			if version != "" {
				c.AgentType, c.ToolPinVersion, c.SpanId = "claude_code", contextledger.PinVersion, []byte("spanspan")
				if session != "three" { // whose edge does not send these yet
					c.TraceSession, c.EndUser, c.OnBehalfOf = "trace-"+session, "jane\x00", strings.Repeat("s", 300)
				}
				c.ToolDefinitions = []*pb.ToolDefinitionProto{{Server: "docs", Tool: "search", Hash: []byte(strings.Repeat(version, 16))}, {Server: "bad"}}
			}
			_, err := s.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot-1",
				SequenceNumber: seq, LedgerCalls: []*pb.LedgerCallProto{c}})
			require.NoError(t, err)
		}
		agenttrace.SetEnabled(true)
		t.Cleanup(func() { agenttrace.SetEnabled(false) })
		send(a, 1, "one", "1")
		send(a, 2, "older", "")
		var pin models.ToolDefinitionPin
		require.NoError(t, db.First(&pin).Error)
		assert.Equal(t, models.IntegrityPending, pin.Status)
		require.NoError(t, db.Model(&pin).Updates(map[string]any{"status": models.IntegrityApproved, "approved_at": now}).Error)
		send(a, 3, "two", "2")
		send(b, 3, "two", "2")
		send(b, 4, "three", "2")
		var alerts []models.IntegrityAlert
		require.NoError(t, db.Find(&alerts).Error)
		require.Len(t, alerts, 1)
		assert.Equal(t, &pin.ID, alerts[0].PreviousVersionID)
		var sessions []string
		require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Order("session_id").Pluck("session_id", &sessions).Error)
		assert.Equal(t, []string{"three", "two"}, sessions)
		var rows []models.IntegrityAlertSession
		require.NoError(t, db.Order("session_id").Find(&rows).Error)
		assert.Equal(t, models.IntegrityCaller{TraceSession: "three"}, rows[0].IntegrityCaller)
		assert.Equal(t, []byte("spanspan"), rows[0].SpanID)
		assert.Equal(t, models.IntegrityCaller{TraceSession: "trace-two", EndUser: "jane", OnBehalfOf: models.BoundTraceIdentity(strings.Repeat("s", 300))}, rows[1].IntegrityCaller)
		calls, _ := countLedger(t, db)
		assert.EqualValues(t, 4, calls)

		// Without Studio's agent tracing nobody could erase a person.
		agenttrace.SetEnabled(false)
		send(a, 5, "untraced", "2")
		var untraced models.IntegrityAlertSession
		require.NoError(t, db.Where("session_id = ?", "untraced").First(&untraced).Error)
		assert.Equal(t, models.IntegrityCaller{TraceSession: "trace-untraced"}, untraced.IntegrityCaller)
	})
}

// A tool's versions belong to the namespace of the edge's credential, whatever
// the pulse says. All spellings of the default namespace are one.
func TestSendAnalyticsPulse_ToolDefinitionNamespaces_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is Enterprise")
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a, _ := ledgerReplicas(t, e, db)
		now := time.Now().UTC().Truncate(time.Microsecond)
		for n, namespace := range []string{"", "global", "default", "team-a", "team-b", "team-a"} {
			c := wireCall(fmt.Sprint("gw-", n), now, 1)
			c.SessionId = fmt.Sprint("s", n)
			c.AgentType, c.ToolPinVersion = "claude_code", contextledger.PinVersion
			c.ToolDefinitions = []*pb.ToolDefinitionProto{{Server: "docs", Tool: "search", Hash: []byte(strings.Repeat("1", 16))}}
			_, err := a.SendAnalyticsPulse(edgeCtx(namespace), &pb.AnalyticsPulse{EdgeId: fmt.Sprint("edge-", n), EdgeNamespace: namespace, BootId: "boot-1",
				SequenceNumber: 1, LedgerCalls: []*pb.LedgerCallProto{c}})
			require.NoError(t, err, namespace)
		}
		var namespaces []string
		require.NoError(t, db.Model(&models.ToolDefinitionPin{}).Order("namespace").Pluck("namespace", &namespaces).Error)
		assert.Equal(t, []string{models.DefaultNamespace, "team-a", "team-b"}, namespaces)
	})
}

// Instruction files come with a call's rows, and an alert for one that changed.
func TestSendAnalyticsPulse_InstructionFiles_Postgres(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("the context ledger is Enterprise")
	}
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a, b := ledgerReplicas(t, e, db)
		c := wireCall("gw", time.Now().UTC().Truncate(time.Microsecond), 1)
		c.AgentType, c.InstructionFileVersion = "claude_code", contextledger.FilesVersion
		hash := []byte(strings.Repeat("h", 16))
		c.InstructionFiles = []*pb.InstructionFileProto{{Name: "CLAUDE.md", Hash: hash, PathHash: hash, Confidence: "high", Flags: []string{contextledger.FlagChanged}},
			{Name: "/work/CLAUDE.md", Hash: hash, PathHash: hash, Confidence: "high"}}
		for _, s := range []*ControlServer{a, b} { // the second time is a repeat
			_, err := s.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{EdgeId: "edge-1", EdgeNamespace: "test", BootId: "boot-1",
				SequenceNumber: 1, LedgerCalls: []*pb.LedgerCallProto{c}})
			require.NoError(t, err)
		}
		var names []string
		require.NoError(t, db.Model(&models.InstructionFileVersion{}).Pluck("name", &names).Error)
		assert.Equal(t, []string{"CLAUDE.md"}, names)
		var alerts, sessions int64
		require.NoError(t, db.Model(&models.IntegrityAlert{}).Count(&alerts).Error)
		require.NoError(t, db.Model(&models.IntegrityAlertSession{}).Count(&sessions).Error)
		assert.Equal(t, []int64{1, 1}, []int64{alerts, sessions})
	})
}
