package analytics

import (
	"context"
	"math/rand"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// DatabaseHandler implements AnalyticsHandler using the existing database/channel system
type DatabaseHandler struct {
	db             *gorm.DB
	chatRecordChan chan *models.LLMChatRecord
	logEntryChan   chan *models.LLMChatLogEntry
	toolCallChan   chan *models.ToolCallRecord
	proxyLogChan   chan *models.ProxyLog
	// Batch processing channels for async non-blocking batch operations
	chatRecordBatchChan chan []*models.LLMChatRecord
	proxyLogBatchChan   chan []*models.ProxyLog
	complianceEventChan chan []*models.ComplianceEvent
	mcpCallChan         chan []models.MCPCallRecord
	recStarted          bool
	recMutex            sync.RWMutex
	// teams attributes spend records to their team before they are written.
	teams *teamStamper
	// repositories resolves the repositories the records name.
	repositories *repositories
	// agentTypes keeps the agent type catalog up to date from the records,
	// nil without WithAgentTypeCatalog.
	agentTypes *agentTypes
	// ledgerRollups is set by WithLedgerRollups.
	ledgerRollups bool
	ctx           context.Context
	cancel        context.CancelFunc
	// workerDone is closed when the worker has returned.
	workerDone chan struct{}
	// recordsDone is closed when the analytics writer has returned: no more
	// sessions come from it.
	recordsDone chan struct{}
	// sessions is written by a worker of its own (sessions.go).
	sessions sessionQueue
	// Agent tracing capture staging (capture.go). The queue and its flusher
	// start on the first capture event; the batch channel always exists so
	// the worker can select on it.
	capture          *agenttrace.Queue
	captureKick      chan struct{}
	captureOnce      sync.Once
	captureBatchChan chan agenttrace.Batch
}

// Security: Pattern to detect sensitive data in error messages that should be redacted
var sensitiveDataPattern = regexp.MustCompile(`(?i)(token|key|secret|password|credential|authorization|bearer|api_key|auth)\s*[:=]\s*['"]?([^\s'",]+)['"]?`)

// sanitizeError removes potentially sensitive data from error messages for safe logging
// bufferSizeSetting is SetBufferSize's value; 0 means the environment.
var bufferSizeSetting atomic.Int64

// SetBufferSize sets how many records wait in memory to be written (Studio
// passes AppConf.AnalyticsBufferSize); without it, ANALYTICS_BUFFER_SIZE
// decides. Call it before StartRecording.
func SetBufferSize(n int) {
	bufferSizeSetting.Store(int64(n))
}

func sanitizeError(err error) string {
	if err == nil {
		return ""
	}

	errStr := err.Error()

	// Redact sensitive data patterns
	sanitized := sensitiveDataPattern.ReplaceAllStringFunc(errStr, func(match string) string {
		// Extract the key part (first capture group)
		parts := sensitiveDataPattern.FindStringSubmatch(match)
		if len(parts) >= 2 {
			key := parts[1]
			// Determine the separator used
			if strings.Contains(match, ":") {
				return key + ": ***REDACTED***"
			}
			return key + "=***REDACTED***"
		}
		return "***REDACTED***"
	})

	return sanitized
}

// Option changes what a database handler does besides storing records.
type Option func(*DatabaseHandler)

// WithAgentTypeCatalog keeps Studio's agent type catalog up to date from the
// records, and flags those whose agent version it does not accept. It needs
// the agent_types table, which Studio's migrations make and Migrate does not.
func WithAgentTypeCatalog() Option {
	return func(h *DatabaseHandler) { h.agentTypes = newAgentTypes(h.db) }
}

// WithLedgerRollups requests the context ledger's rollups of what is stored, in
// Enterprise Edition while the ledger is on. It needs the ledger's tables, which
// Studio's migrations make and Migrate does not.
func WithLedgerRollups() Option {
	return func(h *DatabaseHandler) { h.ledgerRollups = config.IsEnterprise() }
}

// NewDatabaseHandler creates a new database analytics handler. The tables it
// needs are those Migrate makes.
func NewDatabaseHandler(ctx context.Context, db *gorm.DB, opts ...Option) *DatabaseHandler {
	ctx, cancel := context.WithCancel(ctx)

	h := &DatabaseHandler{
		db:     db,
		ctx:    ctx,
		cancel: cancel,
		teams:  newTeamStamper(db),

		repositories: newRepositories(db),
	}
	for _, opt := range opts {
		opt(h)
	}
	if h.agentTypes != nil {
		h.agentTypes.refresh(ctx) // so that the first records can be flagged
	}

	// Initialize and start the handler
	h.start()

	return h
}

// start initializes channels and starts background workers
func (h *DatabaseHandler) start() {
	h.recMutex.Lock()
	if h.recStarted {
		h.recMutex.Unlock()
		return
	}
	h.recStarted = true
	h.recMutex.Unlock()

	defaultBufferSize := 1000
	analyticsBufferSizeStr := os.Getenv("ANALYTICS_BUFFER_SIZE")
	if n := bufferSizeSetting.Load(); n > 0 {
		defaultBufferSize = int(n)
	} else if analyticsBufferSizeStr != "" {
		bfr, err := strconv.Atoi(analyticsBufferSizeStr)
		if err != nil {
			logger.Warnf("ANALYTICS_BUFFER_SIZE must be a string, error: %s", sanitizeError(err))
		} else {
			defaultBufferSize = bfr
		}
	}

	logger.Infof("Starting database analytics handler with buffer_size: %d", defaultBufferSize)

	h.chatRecordChan = make(chan *models.LLMChatRecord, defaultBufferSize)
	h.logEntryChan = make(chan *models.LLMChatLogEntry, defaultBufferSize)
	h.toolCallChan = make(chan *models.ToolCallRecord, defaultBufferSize)
	h.proxyLogChan = make(chan *models.ProxyLog, defaultBufferSize)

	// Initialize batch processing channels with smaller buffer for batches
	batchBufferSize := defaultBufferSize / 10 // Batches are larger, so fewer slots needed
	if batchBufferSize < 10 {
		batchBufferSize = 10
	}
	h.chatRecordBatchChan = make(chan []*models.LLMChatRecord, batchBufferSize)
	h.proxyLogBatchChan = make(chan []*models.ProxyLog, batchBufferSize)
	h.complianceEventChan = make(chan []*models.ComplianceEvent, batchBufferSize)
	h.captureBatchChan = make(chan agenttrace.Batch, 4)
	h.mcpCallChan = make(chan []models.MCPCallRecord, batchBufferSize)

	// Start background workers. A panic writing one record loses that
	// record, not the worker (nor the process); workerDone closes once the
	// worker has stopped for good. MCP call records (ingested from Tyk Pump
	// in batches of thousands) have a writer of their own, so a burst of
	// them never delays, or crowds out, the chat records budgets are
	// computed from. Agent sessions have one too: they are updated in place,
	// so their writes wait for other replicas and are tried again. So has the
	// agent type catalog: no record waits for that table.
	h.workerDone = make(chan struct{})
	h.recordsDone = make(chan struct{})
	var workers sync.WaitGroup
	workers.Add(3)
	go func() {
		defer workers.Done()
		defer close(h.recordsDone)
		safe.Loop("analytics writer", h.ctx.Done(), h.startWorker)
	}()
	go func() {
		defer workers.Done()
		safe.Loop("analytics MCP writer", h.ctx.Done(), h.mcpWorker)
	}()
	h.startSessionWriter(workers.Done)
	if h.agentTypes != nil {
		workers.Add(1)
		go func() {
			defer workers.Done()
			safe.Loop("agent type catalog", h.ctx.Done(), func() { h.agentTypes.run(h.ctx, h.recordsDone) })
		}()
	}
	go func() {
		workers.Wait()
		close(h.workerDone)
	}()
}

// mcpWorker writes MCP call batches until the handler stops.
func (h *DatabaseHandler) mcpWorker() {
	for {
		if h.ctx.Err() != nil {
			return
		}
		select {
		case calls := <-h.mcpCallChan:
			err := h.createRecordWithRetry(func() error {
				return h.db.CreateInBatches(calls, 100).Error
			})
			if err != nil {
				logger.Warnf("Error creating MCP call records (%d): %s", len(calls), sanitizeError(err))
			}
		case <-h.ctx.Done():
			return
		}
	}
}

// waitStopped waits, up to d, for the worker of a stopped handler (its
// context done) to return. A running handler returns at once.
func (h *DatabaseHandler) waitStopped(d time.Duration) {
	if h.workerDone == nil || h.ctx.Err() == nil {
		return
	}
	select {
	case <-h.workerDone:
	case <-time.After(d):
	}
}

// startWorker runs the main worker loop for handling database writes
func (h *DatabaseHandler) startWorker() {
	for {
		// Stopping wins over buffered records: select picks among ready
		// cases at random, so without this a stopped handler could go on
		// writing its buffers out after Stop returned.
		if h.ctx.Err() != nil {
			h.shutdown()
			return
		}
		select {
		case record := <-h.chatRecordChan:
			h.teams.stamp(record)
			h.agentTypes.flag(record)
			h.repositories.stamp(record)
			one := []*models.LLMChatRecord{record}
			err := h.repositories.store(one, func() error {
				return h.createRecordWithRetry(func() error { return h.storeChatRecords(one) })
			})
			if err != nil {
				logger.Log.Warn().
					Str("error", sanitizeError(err)).
					Str("model", record.Name).
					Time("timestamp", record.TimeStamp).
					Msg("Error creating chat record")
			} else {
				h.queueSessions([]*models.LLMChatRecord{record})
				h.agentTypes.note(record)
				logger.Log.Debug().
					Str("model", record.Name).
					Uint("app_id", record.AppID).
					Uint("llm_id", record.LLMID).
					Float64("cost_raw", record.Cost).
					Float64("cost_adjusted", record.Cost/10000).
					Time("timestamp", record.TimeStamp).
					Msg("Created chat record")
			}
		case logEntry := <-h.logEntryChan:
			err := h.createRecordWithRetry(func() error {
				return h.db.Create(logEntry).Error
			})
			if err != nil {
				logger.Warnf("Error creating chat log entry: %s", sanitizeError(err))
			}
		case toolCall := <-h.toolCallChan:
			err := h.createRecordWithRetry(func() error {
				return h.db.Create(toolCall).Error
			})
			if err != nil {
				logger.Warnf("Error creating tool call record: %s", sanitizeError(err))
			}
		case proxyLog := <-h.proxyLogChan:
			h.teams.stampLogs([]*models.ProxyLog{proxyLog})
			err := h.createRecordWithRetry(func() error {
				return h.db.Create(proxyLog).Error
			})
			if err != nil {
				logger.Warnf("Error creating proxy log: %s", sanitizeError(err))
			}
		case records := <-h.chatRecordBatchChan:
			h.teams.stampBatch(records)
			h.agentTypes.flag(records...)
			h.repositories.stamp(records...)
			startTime := time.Now()
			err := h.repositories.store(records, func() error {
				return h.createRecordWithRetry(func() error { return h.storeChatRecords(records) })
			})
			processingTime := time.Since(startTime)

			if err != nil {
				logger.Log.Warn().
					Str("error", sanitizeError(err)).
					Int("count", len(records)).
					Int64("processing_time_ms", processingTime.Milliseconds()).
					Msg("Error creating chat record batch")
			} else {
				h.queueSessions(records)
				h.agentTypes.note(records...)
				logger.Log.Debug().
					Int("count", len(records)).
					Int64("processing_time_ms", processingTime.Milliseconds()).
					Float64("records_per_second", float64(len(records))/processingTime.Seconds()).
					Str("first_model", records[0].Name).
					Time("timestamp", records[0].TimeStamp).
					Msg("Created chat record batch")
			}
		case logs := <-h.proxyLogBatchChan:
			h.teams.stampLogs(logs)
			startTime := time.Now()
			err := h.createRecordWithRetry(func() error {
				return h.db.CreateInBatches(logs, 100).Error
			})
			if err != nil && len(logs) > 1 && h.ctx.Err() == nil {
				// The batch is one transaction, so one row the database
				// refuses (an edge value over a column's size on Postgres)
				// lost them all: write row by row so only that row is lost.
				err = h.createProxyLogsOneByOne(logs)
			}
			processingTime := time.Since(startTime)

			if err != nil {
				logger.Log.Warn().
					Str("error", sanitizeError(err)).
					Int("count", len(logs)).
					Int64("processing_time_ms", processingTime.Milliseconds()).
					Msg("Error creating proxy log batch")
			} else {
				logger.Log.Debug().
					Int("count", len(logs)).
					Int64("processing_time_ms", processingTime.Milliseconds()).
					Float64("records_per_second", float64(len(logs))/processingTime.Seconds()).
					Str("first_vendor", logs[0].Vendor).
					Time("timestamp", logs[0].TimeStamp).
					Msg("Created proxy log batch")
			}
		case events := <-h.complianceEventChan:
			err := h.createRecordWithRetry(func() error {
				return h.db.CreateInBatches(events, 100).Error
			})
			if err != nil {
				logger.Warnf("Error creating compliance events: %s", sanitizeError(err))
			} else {
				complianceEventsStored(events)
			}
		case b := <-h.captureBatchChan:
			h.writeCaptureBatch(b)
		case <-h.ctx.Done():
			h.shutdown()
			return
		}
	}
}

// shutdown marks the handler stopped as its worker returns.
func (h *DatabaseHandler) shutdown() {
	logger.Info("shutting down database analytics handler")
	h.recMutex.Lock()
	h.recStarted = false
	h.recMutex.Unlock()
	// The channels stay open: a recorder that checked recStarted
	// before this point may still send, and a send on a closed
	// channel panics. Nothing ranges over them, so leaving them
	// open only leaves unread records in the buffers.
}

// createRecordWithRetry executes database operations with retry logic for lock errors
// createProxyLogsOneByOne writes the rows of a proxy log batch that failed as
// a whole, each on its own. It returns the last row error, if any row was
// refused, and nil (having logged the refused rows) when any were written.
func (h *DatabaseHandler) createProxyLogsOneByOne(logs []*models.ProxyLog) error {
	var lastErr error
	failed := 0
	for _, l := range logs {
		// A rolled-back batch may have assigned ids; let the database
		// assign them again.
		l.ID, l.Model.ID = 0, 0
		if err := h.createRecordWithRetry(func() error { return h.db.Create(l).Error }); err != nil {
			lastErr = err
			failed++
		}
	}
	if failed == len(logs) {
		return lastErr
	}
	if failed > 0 {
		logger.Log.Warn().
			Str("error", sanitizeError(lastErr)).
			Int("failed", failed).
			Int("count", len(logs)).
			Msg("Proxy log rows refused by the database; the rest of the batch was written")
	}
	return nil
}

func (h *DatabaseHandler) createRecordWithRetry(createFn func() error) error {
	maxRetries := 5
	baseDelay := 50 * time.Millisecond

	for attempt := 0; attempt < maxRetries; attempt++ {
		err := createFn()
		if err == nil {
			return nil
		}

		// Check if this is a database lock error
		if isLockedError(err) {
			if attempt < maxRetries-1 {
				// Exponential backoff with jitter
				delay := baseDelay * time.Duration(1<<attempt)
				// Add some jitter to prevent thundering herd
				jitter := time.Duration(rand.Intn(50)) * time.Millisecond
				totalDelay := delay + jitter

				logger.Debugf("Database locked, retrying database operation (attempt %d/%d, delay %dms)",
					attempt+1, maxRetries, totalDelay.Milliseconds())

				select {
				case <-time.After(totalDelay):
					continue
				case <-h.ctx.Done():
					return h.ctx.Err()
				}
			}
		}

		// For non-lock errors or final attempt, return the error
		return err
	}

	return nil
}

// isLockedError reports whether SQLite refused a write because of another one.
func isLockedError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "SQLITE_BUSY")
}

// Stop gracefully stops the database handler
func (h *DatabaseHandler) Stop() {
	if h.cancel != nil {
		h.cancel()
	}
	// Wait for a write in progress (bounded: a write stuck on the database
	// must not hold up shutdown), so nothing is written after Stop returns.
	if h.workerDone != nil {
		select {
		case <-h.workerDone:
		case <-time.After(stopWait):
			logger.Warnf("Analytics worker still writing %s after Stop; not waiting longer", stopWait)
		}
	}
}

// stopWait bounds how long Stop waits for the worker.
var stopWait = 5 * time.Second

// Implement AnalyticsHandler interface methods
func (h *DatabaseHandler) RecordChatRecord(_ context.Context, record *models.LLMChatRecord) {
	h.recMutex.RLock()
	if !h.recStarted {
		logger.Warnf("Analytics recording not started, dropping chat record: model=%s, app_id=%d, llm_id=%d, cost=%.2f", record.Name, record.AppID, record.LLMID, record.Cost)
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	select {
	case <-h.ctx.Done():
		logger.Warnf("Dropping chat record due to cancellation: %s", h.ctx.Err())
		return
	case h.chatRecordChan <- record:
		logger.Debugf("Sent chat record to channel: model=%s, app_id=%d, llm_id=%d, cost=%.2f", record.Name, record.AppID, record.LLMID, record.Cost)
	default:
		logger.Warnf("Chat record buffer full, dropping record: model=%s, app_id=%d, llm_id=%d", record.Name, record.AppID, record.LLMID)
	}
}

func (h *DatabaseHandler) RecordProxyLog(_ context.Context, log *models.ProxyLog) {
	h.recMutex.RLock()
	if !h.recStarted {
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	select {
	case <-h.ctx.Done():
		logger.Warnf("dropping proxy log record due to cancellation: %s", h.ctx.Err())
		return
	case h.proxyLogChan <- log:
	default:
		logger.Warn("proxy log buffer full, dropping log")
	}
}

func (h *DatabaseHandler) RecordToolCall(ctx context.Context, name string, timestamp time.Time, execTime int, toolID uint) {
	h.recMutex.RLock()
	if !h.recStarted {
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	tcEntry := &models.ToolCallRecord{
		ToolID:    toolID,
		Name:      name,
		ExecTime:  execTime,
		TimeStamp: timestamp,
	}
	stampToolCallIdentity(ctx, tcEntry)

	select {
	case <-h.ctx.Done():
		logger.Warnf("dropping tool call record due to cancellation: %s", h.ctx.Err())
		return
	case h.toolCallChan <- tcEntry:
	default:
		logger.Warn("tool call buffer full, dropping tool call")
	}
}

// RecordChatLogEntry implements analytics.AnalyticsHandler
func (h *DatabaseHandler) RecordChatLogEntry(_ context.Context, logEntry *models.LLMChatLogEntry) {
	h.recMutex.RLock()
	if !h.recStarted {
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	select {
	case <-h.ctx.Done():
		logger.Warnf("dropping chat log record due to cancellation: %s", h.ctx.Err())
		return
	case h.logEntryChan <- logEntry:
	default:
		logger.Warn("chat log buffer full, dropping log")
	}
}

// RecordChatRecordsBatch records multiple chat records asynchronously using background worker
// This method is non-blocking and returns immediately to avoid impacting request latency
func (h *DatabaseHandler) RecordChatRecordsBatch(_ context.Context, records []*models.LLMChatRecord) {
	if len(records) == 0 {
		return
	}

	h.recMutex.RLock()
	if !h.recStarted {
		logger.Warnf("Analytics recording not started, dropping batch of chat records, count: %d", len(records))
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	// Send batch to async worker - non-blocking to avoid request latency
	select {
	case <-h.ctx.Done():
		logger.Warnf("Dropping chat record batch due to cancellation: %s", h.ctx.Err())
		return
	case h.chatRecordBatchChan <- records:
		logger.Debugf("Sent chat record batch to async worker, count: %d", len(records))
	default:
		logger.Warnf("Chat record batch buffer full, dropping batch, count: %d", len(records))
	}
}

// RecordProxyLogsBatch records multiple proxy logs asynchronously using background worker
// This method is non-blocking and returns immediately to avoid impacting request latency
func (h *DatabaseHandler) RecordProxyLogsBatch(_ context.Context, logs []*models.ProxyLog) {
	if len(logs) == 0 {
		return
	}

	h.recMutex.RLock()
	if !h.recStarted {
		logger.Warnf("Analytics recording not started, dropping batch of proxy logs, count: %d", len(logs))
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	// Send batch to async worker - non-blocking to avoid request latency
	select {
	case <-h.ctx.Done():
		logger.Warnf("Dropping proxy log batch due to cancellation: %s", h.ctx.Err())
		return
	case h.proxyLogBatchChan <- logs:
		logger.Debugf("Sent proxy log batch to async worker, count: %d", len(logs))
	default:
		logger.Warnf("Proxy log batch buffer full, dropping batch, count: %d", len(logs))
	}
}

// RecordComplianceEvents records filter script compliance events asynchronously
func (h *DatabaseHandler) RecordComplianceEvents(_ context.Context, events []*models.ComplianceEvent) {
	if len(events) == 0 {
		return
	}

	h.recMutex.RLock()
	if !h.recStarted {
		h.recMutex.RUnlock()
		return
	}
	h.recMutex.RUnlock()

	select {
	case <-h.ctx.Done():
		logger.Warnf("dropping compliance events due to cancellation: %s", h.ctx.Err())
		return
	case h.complianceEventChan <- events:
	default:
		logger.Warn("compliance event buffer full, dropping events")
	}
}

// RecordMCPCalls queues MCP calls for the MCP writer. The writer writes the
// slice it is given, so the caller must not reuse it. ErrRecorderBusy means
// the batch was not queued (buffer full, or the handler stopped): the
// ingest endpoint answers 503 so the pump retries it.
func (h *DatabaseHandler) RecordMCPCalls(_ context.Context, records []models.MCPCallRecord) error {
	if len(records) == 0 {
		return nil
	}

	h.recMutex.RLock()
	if !h.recStarted {
		h.recMutex.RUnlock()
		return ErrRecorderBusy
	}
	h.recMutex.RUnlock()

	for i := range records {
		records[i].ClampLengths()
	}

	select {
	case <-h.ctx.Done():
		return ErrRecorderBusy
	case h.mcpCallChan <- records:
		return nil
	default:
		logger.Warnf("MCP call record buffer full, refusing batch, count: %d", len(records))
		return ErrRecorderBusy
	}
}

// SetAsGlobalHandler sets this handler as the global analytics handler
func (h *DatabaseHandler) SetAsGlobalHandler() {
	SetHandler(h)
}

// Migrate creates or updates the analytics tables. pkg/studio runs it with
// the other migrations under the cross-instance migration lock. The handler
// does not migrate: it may write to a database whose schema another instance
// owns, so whoever owns the schema calls Migrate before recording starts.
func Migrate(db *gorm.DB) error {
	return models.MigrateAnalytics(db)
}
