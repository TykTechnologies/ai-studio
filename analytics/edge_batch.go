package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/agentintegrity"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// EdgeBatch is the records of one analytics pulse from an edge, to be stored
// together and at most once.
//
// An edge sends a batch again when it did not get the acknowledgement,
// typically because the control plane that stored it went away before
// answering and the edge moved to another one (features/ActiveActive.md,
// Phase 2). The other Record functions cannot make that safe: they queue
// records for a background writer and return, so nothing ties "this batch was
// stored" to the records. RecordEdgeBatch writes the records and the batch's
// key in one transaction and returns when it has committed.
type EdgeBatch struct {
	// Key identifies the batch: models.EdgeAnalyticsBatchKey.
	Key string
	// EdgeID is the edge that sent it.
	EdgeID string

	ProxyLogs        []*models.ProxyLog
	ChatRecords      []*models.LLMChatRecord
	ComplianceEvents []*models.ComplianceEvent
	ToolCalls        []*models.ToolCallRecord
	// LedgerCalls are context ledger rows (Enterprise).
	LedgerCalls []*models.LedgerCallRows
}

// Records is the number of records in the batch.
func (b *EdgeBatch) Records() int {
	return len(b.ProxyLogs) + len(b.ChatRecords) + len(b.ComplianceEvents) + len(b.ToolCalls) + len(b.LedgerCalls)
}

// EdgeBatchRecorder is implemented by handlers that can store an edge's
// batch once. It is optional, as MCPCallRecorder is: a host's own
// AnalyticsHandler keeps compiling without it, and an edge's batches are
// then recorded as before, without de-duplication.
type EdgeBatchRecorder interface {
	// RecordEdgeBatch stores the batch and returns once it is committed.
	// stored is false, with no error, when a batch with this key was stored
	// before: nothing was written. An error means nothing was stored and
	// the edge should send the batch again; ErrEdgeBatchUnsupported means
	// this handler cannot store batches this way at all.
	RecordEdgeBatch(ctx context.Context, b *EdgeBatch) (stored bool, err error)
}

// ErrEdgeBatchUnsupported is returned by RecordEdgeBatch when the handler in
// use cannot store a batch once. The caller records the batch's records the
// usual way.
var ErrEdgeBatchUnsupported = errors.New("analytics handler cannot store an edge batch once")

// RecordEdgeBatch stores an edge's batch once through the handler for ctx.
// See EdgeBatchRecorder for what it returns.
func RecordEdgeBatch(ctx context.Context, b *EdgeBatch) (stored bool, err error) {
	h, release := handlerFor(ctx)
	defer release()
	r, ok := h.(EdgeBatchRecorder)
	if !ok {
		return false, ErrEdgeBatchUnsupported
	}
	return r.RecordEdgeBatch(ctx, b)
}

// markOwnerVisible sets OwnerVisible on the events whose metadata marks them
// for the App's owners, as RecordComplianceEvents does.
func markOwnerVisible(events []*models.ComplianceEvent) {
	for _, e := range events {
		if e != nil && !e.OwnerVisible && strings.Contains(e.Metadata, `"owner_visible":true`) {
			var m map[string]any
			if json.Unmarshal([]byte(e.Metadata), &m) == nil {
				e.OwnerVisible, _ = m["owner_visible"].(bool)
			}
		}
	}
}

// edgeBatchPruneInterval is how often a handler that stores batches deletes
// the batch records past their retention.
const edgeBatchPruneInterval = time.Hour

// lastEdgeBatchPrune is when this process last pruned, in Unix seconds.
var lastEdgeBatchPrune atomic.Int64

// RecordEdgeBatch implements EdgeBatchRecorder. One transaction records the
// batch's key and writes its records; a key that is already there ends it
// with nothing written. A row the database refuses on its own (an edge value
// over a column's size on Postgres) is left out and logged, as the background
// writer does for proxy logs, so one bad record cannot keep an edge sending
// the same batch for a day; any other failure fails the whole batch, and the
// edge sends it again.
func (h *DatabaseHandler) RecordEdgeBatch(ctx context.Context, b *EdgeBatch) (bool, error) {
	if b == nil || b.Key == "" {
		return false, errors.New("edge batch needs a key")
	}
	h.recMutex.RLock()
	started := h.recStarted
	h.recMutex.RUnlock()
	if !started {
		return false, errors.New("analytics recording is not started")
	}

	h.teams.stampBatch(b.ChatRecords)
	h.agentTypes.flag(b.ChatRecords...)
	h.repositories.stamp(b.ChatRecords...)
	h.teams.stampLogs(b.ProxyLogs)
	markOwnerVisible(b.ComplianceEvents)

	now := time.Now()
	stored := false
	refused := 0
	var alerts, fileAlerts models.IntegrityOpened
	store := func() error {
		stored, refused, alerts, fileAlerts = false, 0, models.IntegrityOpened{}, models.IntegrityOpened{}
		// An attempt that was rolled back may have assigned ids; let the
		// database assign them again.
		for _, l := range b.ProxyLogs {
			l.ID, l.Model.ID = 0, 0
		}
		for _, r := range b.ChatRecords {
			r.ID, r.Model.ID = 0, 0
		}
		for _, e := range b.ComplianceEvents {
			e.ID = 0
		}
		for _, c := range b.ToolCalls {
			c.ID = 0
		}
		return h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			claimed, err := models.ClaimEdgeAnalyticsBatch(tx, b.Key, b.EdgeID, now)
			if err != nil || !claimed {
				return err
			}
			for _, create := range []func() (int, error){
				func() (int, error) { return createRows(tx, b.ProxyLogs, func(l *models.ProxyLog) { l.ID = 0 }) },
				func() (int, error) { return createRows(tx, b.ChatRecords, func(r *models.LLMChatRecord) { r.ID = 0 }) },
				func() (int, error) {
					return createRows(tx, b.ComplianceEvents, func(e *models.ComplianceEvent) { e.ID = 0 })
				},
				func() (int, error) { return createRows(tx, b.ToolCalls, func(c *models.ToolCallRecord) { c.ID = 0 }) },
			} {
				n, err := create()
				if err != nil {
					return err
				}
				refused += n
			}
			if err := h.repositories.hold(tx, repositoryIDs(storedRecords(b.ChatRecords))); err != nil {
				return err
			}
			left, why, err := models.StoreLedgerCalls(tx, b.LedgerCalls)
			if err != nil {
				return err
			}
			if left > 0 {
				logger.Log.Warn().Str("error", sanitizeError(why)).Int("calls", left).Msg("Edge analytics batch: context ledger calls refused by the database")
			}
			refused += left
			if alerts, err = storeToolDefinitions(tx, b.LedgerCalls, now); err != nil {
				return err
			}
			if fileAlerts, err = storeInstructionFiles(tx, b.LedgerCalls, now); err != nil {
				return err
			}
			for _, opened := range []models.IntegrityOpened{alerts, fileAlerts} {
				if err := agentintegrity.Record(tx, opened, now); err != nil {
					return err
				}
			}
			h.requestLedgerRolls(tx, storedRecords(b.ChatRecords), b.LedgerCalls, now)
			// SQLite can roll the transaction back by itself, on a full disk for
			// one. Should an error like that go unseen above, the next savepoint
			// starts a transaction that would commit without the batch.
			var kept int64
			if err := tx.Model(&models.EdgeAnalyticsBatch{}).Where("key = ?", b.Key).Count(&kept).Error; err != nil {
				return err
			}
			if kept == 0 {
				return errors.New("the database rolled the edge batch back")
			}
			stored = true
			return nil
		})
	}
	err := h.repositories.store(b.ChatRecords, func() error { return h.createRecordWithRetry(store) })
	if err != nil {
		return false, err
	}
	if !stored {
		return false, nil
	}
	if refused > 0 {
		logger.Log.Warn().
			Str("edge_id", b.EdgeID).
			Int("refused", refused).
			Int("records", b.Records()).
			Msg("Edge analytics batch: rows refused by the database were left out; the rest of the batch was stored")
	}

	if len(alerts.Alerts) > 0 {
		logger.Log.Warn().Str("edge_id", b.EdgeID).Int("alerts", len(alerts.Alerts)).
			Msg("Coding agents have tool definitions that nobody approved, though earlier ones were, or that hide text: integrity alerts opened")
	}
	if len(fileAlerts.Alerts) > 0 {
		logger.Log.Warn().Str("edge_id", b.EdgeID).Int("alerts", len(fileAlerts.Alerts)).
			Msg("Coding agents have instruction files that nobody approved though they must be, that changed in a session, or that hide text: integrity alerts opened")
	}
	for _, l := range slices.Concat(alerts.TooMany, fileAlerts.TooMany) {
		logger.Log.Warn().Str("edge_id", b.EdgeID).Uint("app_id", l.AppID).Str("namespace", l.Namespace).Msg("Integrity alert: " + l.Message())
	}

	// Not in the transaction: sessions' rows that are locked or slow must not
	// hold up the spend, nor this batch's locks other replicas.
	records := storedRecords(b.ChatRecords)
	h.queueSessions(records)
	h.agentTypes.note(records...)

	complianceEventsStored(b.ComplianceEvents)
	for _, e := range b.ComplianceEvents {
		metrics.RecordComplianceEvent(ctx, e.EventType, e.Severity, e.FilterName)
	}
	for _, c := range b.ToolCalls {
		metrics.RecordToolCall(ctx, c.Name, "")
	}
	h.pruneEdgeBatches(now)
	return true, nil
}

// storeToolDefinitions and storeInstructionFiles are what models has for them,
// except that they leave out those the database refuses.
func storeToolDefinitions(tx *gorm.DB, calls []*models.LedgerCallRows, now time.Time) (alerts models.IntegrityOpened, err error) {
	var each []*models.LedgerCallRows
	for _, c := range calls {
		for i := range c.Tools {
			one := *c
			one.Tools, one.Files = c.Tools[i:i+1], nil
			each = append(each, &one)
		}
	}
	return storeSightings(tx, each, now, "tool definitions", models.StoreToolDefinitions)
}

func storeInstructionFiles(tx *gorm.DB, calls []*models.LedgerCallRows, now time.Time) (alerts models.IntegrityOpened, err error) {
	var each []*models.LedgerCallRows
	for _, c := range calls {
		for i := range c.Files {
			one := *c
			one.Files, one.Tools = c.Files[i:i+1], nil
			each = append(each, &one)
		}
	}
	return storeSightings(tx, each, now, "instruction files", models.StoreInstructionFiles)
}

// storeSightings runs store for sightings, each with one definition or file.
func storeSightings(tx *gorm.DB, sightings []*models.LedgerCallRows, now time.Time, what string,
	store func(*gorm.DB, []*models.LedgerCallRows, time.Time) (models.IntegrityOpened, error)) (alerts models.IntegrityOpened, err error) {
	var why error
	refused := 0
	var try func([]*models.LedgerCallRows) error
	try = func(part []*models.LedgerCallRows) error {
		if len(part) == 0 {
			return nil
		}
		var opened models.IntegrityOpened
		err := tx.Transaction(func(sp *gorm.DB) (err error) {
			opened, err = store(sp, part, now)
			return err
		})
		switch {
		case err == nil:
			alerts.Alerts, alerts.TooMany = append(alerts.Alerts, opened.Alerts...), append(alerts.TooMany, opened.TooMany...)
			return nil
		case !models.RefusesData(err):
			return err
		case len(part) == 1:
			refused, why = refused+1, err
			return nil
		}
		half := len(part) / 2 // finds the few that are refused in few steps
		if err := try(part[:half]); err != nil {
			return err
		}
		return try(part[half:])
	}
	if err := try(sightings); err != nil {
		return models.IntegrityOpened{}, err
	}
	if refused > 0 {
		logger.Log.Warn().Str("error", sanitizeError(why)).Int("refused", refused).Str("rows", what).Msg("Edge analytics batch: integrity rows refused by the database")
	}
	return alerts, nil
}

// storedRecords leaves out the records the database refused (createRows),
// which have no id: a call that is not stored is not part of a session.
func storedRecords(records []*models.LLMChatRecord) []*models.LLMChatRecord {
	stored := make([]*models.LLMChatRecord, 0, len(records))
	for _, r := range records {
		if r.ID != 0 {
			stored = append(stored, r)
		}
	}
	return stored
}

// createRows inserts rows inside tx and returns how many of them were refused.
// The batch is tried whole first, in a savepoint; if that fails the rows are
// written one by one, each in a savepoint, so only the refused rows are lost.
//
// An error that is not about a row (models.DatabaseFault) is err: tx must be
// rolled back, as the rows can be stored later. Any other is of a row, which
// would fail each time, or of a connection that was lost in another way. Then
// every later statement fails as well, the commit included.
func createRows[T any](tx *gorm.DB, rows []*T, resetID func(*T)) (refused int, err error) {
	if len(rows) == 0 {
		return 0, nil
	}
	err = tx.Transaction(func(sp *gorm.DB) error { return sp.CreateInBatches(rows, 100).Error })
	if err == nil || models.DatabaseFault(err) {
		return 0, err
	}
	for _, row := range rows {
		resetID(row)
		err := tx.Transaction(func(sp *gorm.DB) error { return sp.Create(row).Error })
		if models.DatabaseFault(err) {
			return 0, err
		}
		if err != nil {
			refused++
			logger.Log.Warn().Str("error", sanitizeError(err)).Msg("Edge analytics batch: row refused by the database")
		}
	}
	return refused, nil
}

// pruneEdgeBatches deletes the batch records past their retention, at most
// once per edgeBatchPruneInterval in this process. Every replica that stores
// batches does this; the delete is idempotent.
func (h *DatabaseHandler) pruneEdgeBatches(now time.Time) {
	last := lastEdgeBatchPrune.Load()
	if now.Unix()-last < int64(edgeBatchPruneInterval/time.Second) || !lastEdgeBatchPrune.CompareAndSwap(last, now.Unix()) {
		return
	}
	n, err := models.PruneEdgeAnalyticsBatches(h.db, now)
	if err != nil {
		logger.Warnf("Could not prune stored edge analytics batch records: %s", sanitizeError(err))
	} else if n > 0 {
		logger.Debugf("Pruned %d edge analytics batch record(s) older than %s", n, models.EdgeAnalyticsBatchRetention)
	}
}

// RecordEdgeBatch implements EdgeBatchRecorder: the primary stores the batch
// once, and the sinks get copies of its records only when it was stored, so
// they do not see a repeated batch either.
func (t *Tee) RecordEdgeBatch(ctx context.Context, b *EdgeBatch) (bool, error) {
	r, ok := t.primary.(EdgeBatchRecorder)
	if !ok {
		return false, ErrEdgeBatchUnsupported
	}
	if len(t.sinks) == 0 {
		return r.RecordEdgeBatch(ctx, b)
	}
	logs := make([]*models.ProxyLog, len(b.ProxyLogs))
	for i, l := range b.ProxyLogs {
		logs[i] = copyProxyLog(l)
	}
	recs := make([]*models.LLMChatRecord, len(b.ChatRecords))
	for i, rec := range b.ChatRecords {
		recs[i] = copyChatRecord(rec)
	}
	events := make([]*models.ComplianceEvent, len(b.ComplianceEvents))
	for i, e := range b.ComplianceEvents {
		if e != nil {
			ce := *e
			events[i] = &ce
		}
	}
	calls := make([]models.ToolCallRecord, len(b.ToolCalls))
	for i, c := range b.ToolCalls {
		if c != nil {
			calls[i] = *c
		}
	}
	stored, err := r.RecordEdgeBatch(ctx, b)
	if err != nil || !stored {
		return stored, err
	}
	t.toSinks(func(h AnalyticsHandler) {
		bg := context.Background()
		if len(logs) > 0 {
			h.RecordProxyLogsBatch(bg, logs)
		}
		if len(recs) > 0 {
			h.RecordChatRecordsBatch(bg, recs)
		}
		if len(events) > 0 {
			h.RecordComplianceEvents(bg, events)
		}
		for _, c := range calls {
			h.RecordToolCall(bg, c.Name, c.TimeStamp, c.ExecTime, c.ToolID)
		}
	})
	return true, nil
}
