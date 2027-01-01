// Package capture turns the coding agent calls a gateway has answered into rows
// of the context ledger (contextledger, models/ledger.go).
//
// The gateway hands a Call over after its response was sent. A few workers read
// it, compare it with the calls before it in its thread and pass the rows on.
// Nothing here makes a request wait: when the queue is full, or a body is too
// large, the call has no row and counts as not covered.
package capture

import (
	"context"
	"encoding/hex"
	"errors"
	"hash/maphash"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// Call is a successful model call. The bodies must not change any more.
type Call struct {
	// Row has the session, where the call went and the vendor's tokens. The
	// recorder fills in the rest.
	Row models.LedgerCall
	// Request is the body the gateway sent on, in the format the caller spoke
	// (Row.WireFormat). Received is the body the caller sent, nil when the
	// gateway did not change it.
	Request, Received []byte
	// Response reads the blocks of the response, which is ResponseBytes long.
	Response      func() ([]contextledger.Block, error)
	ResponseBytes int
	// AgentType and SpanID go with the call's tool definitions and instruction
	// files (models.LedgerCallRows).
	AgentType string
	SpanID    []byte
	// Caller reads who the call was for, nil when that is not known. It is
	// called for a call with tool definitions or instruction files only.
	Caller func() models.IntegrityCaller
}

func (c *Call) size() int64 { return int64(len(c.Request) + len(c.Received) + c.ResponseBytes) }

// Entry is a call with the rows of its blocks, as the structural rules classify
// them (contextledger.Rule). What those can't place is CategoryUnclassified.
type Entry struct {
	Call   models.LedgerCall
	Blocks []Block
	// Tools are the tool definitions in the request's Blocks, nil while the hub
	// does not ask for them (SetToolPins).
	Tools []models.ToolSighting
	// Files are the instruction files in the request's Blocks, in their order,
	// under the same condition (SetInstructionFiles).
	Files     []models.FileSighting
	AgentType string
	SpanID    []byte
	models.IntegrityCaller
}

// Block is a row with the content it stands for, which must not leave the
// gateway.
type Block struct {
	models.LedgerBlock
	Content contextledger.Block
	Tool    string // of a tool result, "" when it is not known
}

// Sink takes an entry. It returns false when it had to drop it: later calls
// then do not build on it.
type Sink func(*Entry) bool

// Options are the limits of a Recorder; zero values are the defaults.
type Options struct {
	Workers int // 2
	// QueueBytes bounds the bodies waiting to be read (64 MiB) and BodyBytes
	// those of one call (16 MiB).
	QueueBytes, BodyBytes int64
	// StateBytes bounds what is remembered of the sessions' last calls (128 MiB).
	// A session that does not fit writes all its blocks again with its next call.
	StateBytes int64
}

const queuedCalls = 1024 // per worker

// Recorder makes ledger rows. It is safe for concurrent use.
type Recorder struct {
	opts   Options
	sink   Sink
	config atomic.Pointer[config]
	pins   atomic.Bool
	files  atomic.Bool
	seed   maphash.Seed
	queued atomic.Int64 // bytes
	shards []*shard

	mu     sync.RWMutex // guards closed and sends to the queues
	closed bool
	done   sync.WaitGroup
}

type config struct {
	key      *contextledger.Key
	taxonomy uint
}

// shard is a worker with the threads it alone looks after, so that the calls of
// a thread are read in the order they were answered.
type shard struct {
	queue chan *Call
	state *state
	keyID uint32
	// The calls in state had their tool definitions and instruction files sent.
	pins, files bool
}

// New starts a Recorder. It records nothing until it has a key.
func New(sink Sink, opts Options) *Recorder {
	def := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	if opts.Workers <= 0 {
		opts.Workers = 2
	}
	def(&opts.QueueBytes, 64<<20)
	def(&opts.BodyBytes, 16<<20)
	def(&opts.StateBytes, 128<<20)
	r := &Recorder{opts: opts, sink: sink, seed: maphash.MakeSeed()}
	for range opts.Workers {
		s := &shard{queue: make(chan *Call, queuedCalls), state: newState(opts.StateBytes / int64(opts.Workers))}
		r.shards = append(r.shards, s)
		r.done.Add(1)
		go r.work(s)
	}
	return r
}

var installed atomic.Pointer[Recorder]

// Install makes r the gateway's recorder; nil removes it.
func Install(r *Recorder) { installed.Store(r) }

// Installed is the gateway's recorder, nil when it has none.
func Installed() *Recorder { return installed.Load() }

// SetKey sets the fingerprint key and the taxonomy version stamped on calls. A
// nil key turns the ledger off.
func (r *Recorder) SetKey(key *contextledger.Key, taxonomyVersionID uint) {
	if key == nil {
		r.config.Store(nil)
		return
	}
	r.config.Store(&config{key, taxonomyVersionID})
}

// SetToolPins sets whether entries have their tool definitions, by the rules of
// contextledger.PinVersion.
func (r *Recorder) SetToolPins(on bool) { r.pins.Store(on) }

// SetInstructionFiles sets whether entries have their instruction files, by the
// rules of contextledger.FilesVersion.
func (r *Recorder) SetInstructionFiles(on bool) { r.files.Store(on) }

// On reports whether calls are recorded.
func (r *Recorder) On() bool { return r != nil && r.config.Load() != nil }

// ToolRef is the reference the rows have for a vendor's tool call id
// (contextledger.Key.ToolRef), in hex. It is "" while the ledger is off.
func (r *Recorder) ToolRef(id string) string {
	if r == nil || id == "" {
		return ""
	}
	cfg := r.config.Load()
	if cfg == nil {
		return ""
	}
	ref := cfg.key.ToolRef(id)
	return hex.EncodeToString(ref[:])
}

// Record queues a call. It never blocks.
func (r *Recorder) Record(c *Call) {
	if !r.On() || c.Row.SessionID == "" {
		return
	}
	size := c.size()
	if size > r.opts.BodyBytes {
		metrics.RecordLedgerCall("too_large")
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		return
	}
	if r.queued.Add(size) > r.opts.QueueBytes {
		r.queued.Add(-size)
		metrics.RecordLedgerCall("queue_full")
		return
	}
	select {
	case r.shards[maphash.Comparable(r.seed, threadOf(c))%uint64(len(r.shards))].queue <- c:
	default:
		r.queued.Add(-size)
		metrics.RecordLedgerCall("queue_full")
	}
}

// Close stops taking calls and waits until the queued ones are recorded.
func (r *Recorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		for _, s := range r.shards {
			close(s.queue)
		}
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.done.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Recorder) work(s *shard) {
	defer r.done.Done()
	for c := range s.queue {
		r.handle(s, c)
		r.queued.Add(-c.size())
	}
}

func (r *Recorder) handle(s *shard, c *Call) {
	cfg := r.config.Load()
	if cfg == nil {
		return
	}
	// The bodies are the clients'. One that breaks a reader costs its own row,
	// not the gateway.
	defer func() {
		if p := recover(); p != nil {
			log.Error().Str("request_id", c.Row.RequestID).Msg("Context ledger: a call could not be read") // p may hold content
			metrics.RecordLedgerCall("error")
		}
	}()
	if s.keyID != cfg.key.ID() {
		s.state.clear() // hashes of another key never match
		s.keyID = cfg.key.ID()
	}
	pins, files := r.pins.Load(), r.files.Load()
	if pins && !s.pins || files && !s.files {
		s.state.clear() // threads that are running send theirs too
	}
	s.pins, s.files = pins, files
	thread := threadOf(c)
	entry, next, err := build(cfg, c, s.state.get(thread))
	var known []knownFile
	if err == nil && len(entry.Blocks) <= contextledger.MaxBlocks {
		if pins {
			entry.Tools, err = toolSightings(cfg.key, entry.Blocks)
		}
		if files && err == nil {
			entry.Files, known = fileSightings(cfg.key, entry.Blocks, s.state.files(thread))
		}
		if len(entry.Tools)+len(entry.Files) > 0 {
			entry.AgentType, entry.SpanID = c.AgentType, c.SpanID
			if c.Caller != nil {
				entry.IntegrityCaller = c.Caller()
			}
		}
	}
	switch {
	case errors.Is(err, contextledger.ErrTooLarge):
		metrics.RecordLedgerCall("too_large")
	case errors.Is(err, contextledger.ErrNotCovered):
		metrics.RecordLedgerCall("not_covered")
	case err != nil:
		metrics.RecordLedgerCall("error")
	case len(entry.Blocks) > contextledger.MaxBlocks:
		metrics.RecordLedgerCall("too_large")
	case !r.sink(entry):
		metrics.RecordLedgerCall("sink_full")
	default:
		s.state.add(thread, next)
		if len(entry.Files) > 0 {
			s.state.setFiles(thread, known)
		}
		metrics.RecordLedgerCall("recorded")
	}
}

// toolSightings are the tool definitions among the blocks an entry has rows
// for. As the blocks, they come with the first call of a thread and when they
// change, not with every call. What a tool search finds counts once it is sent
// to the model.
func toolSightings(key *contextledger.Key, blocks []Block) ([]models.ToolSighting, error) {
	content := make([]contextledger.Block, 0, len(blocks))
	for _, b := range blocks {
		if b.Part != contextledger.PartOutput {
			content = append(content, b.Content)
		}
	}
	defs, err := contextledger.Definitions(content, contextledger.MaxBlocks)
	if err != nil || len(defs) == 0 {
		return nil, err
	}
	out := make([]models.ToolSighting, len(defs))
	for i, d := range defs {
		out[i] = models.ToolSighting{Server: d.Server, Tool: d.Tool, HashVersion: contextledger.PinVersion, Hash: raw(key.Pin(d)), Flags: d.Flags}
	}
	return out, nil
}

// knownFile is a version of an instruction file that a thread had.
type knownFile struct {
	path, content contextledger.Hash
	sure          bool // it was the file, not possibly a pasted text
}

// remember adds v, which known does not have, as the version seen last, and
// reports whether it could. When known is full, v takes the place of the oldest
// version of its path. For a path of its own, that of the path not seen for
// longest is forgotten as a whole: with some of its versions left, one it had
// would look like a change. A text that may be pasted takes no place of a file.
func remember(known []knownFile, v knownFile) ([]knownFile, bool) {
	if len(known) < contextledger.MaxFiles {
		return append(known, v), true
	}
	if i := slices.IndexFunc(known, func(k knownFile) bool { return k.path == v.path && (v.sure || !k.sure) }); i >= 0 {
		return append(slices.Delete(known, i, i+1), v), true
	}
	sure, last := map[contextledger.Hash]bool{}, map[contextledger.Hash]int{}
	for i, k := range known {
		sure[k.path], last[k.path] = sure[k.path] || k.sure, i
	}
	// The first version that is the last of its path is of the path not seen for longest.
	i := slices.IndexFunc(known, func(k knownFile) bool { return !sure[k.path] })
	if i < 0 && !v.sure {
		return known, false
	}
	for j, k := range known {
		if last[k.path] == j && (i < 0 || !sure[k.path]) {
			i = j
			break
		}
	}
	oldest := known[i].path
	return append(slices.DeleteFunc(known, func(k knownFile) bool { return k.path == oldest }), v), true
}

// fileSightings are the instruction files among the blocks an entry has rows
// for, which come as its tool definitions do, and the versions the thread had
// by then. known are those before the call.
//
// A file changed in the session when the thread had another version of it, and
// not this one; a notice of some changed lines always says so. Agents that a
// session starts have threads of their own, so files that only one of them has
// are no change. A text that may be pasted does not make the real file a changed
// one, and is a change only of a file that the thread had for sure.
func fileSightings(key *contextledger.Key, blocks []Block, known []knownFile) ([]models.FileSighting, []knownFile) {
	var messages []contextledger.Block
	first := 0
	for _, b := range blocks {
		if b.Part != contextledger.PartInput {
			continue
		}
		if messages == nil {
			first = b.Ordinal
		}
		messages = append(messages, b.Content)
	}
	files, left := contextledger.InstructionFiles(messages, first, contextledger.MaxFiles)
	if left > 0 {
		log.Warn().Int("left_out", left).Int("limit", contextledger.MaxFiles).Msg("Context ledger: a call has too many instruction files; those that hide text go first")
	}
	if len(files) == 0 {
		return nil, known
	}
	known = slices.Clone(known) // the call may still be dropped
	var out []models.FileSighting
	for i := range files {
		f := &files[i]
		v := knownFile{key.FilePath(f), key.File(f), f.Confidence == contextledger.ConfidenceHigh}
		had, hadPath := false, false
		for _, k := range known {
			if k.path == v.path {
				hadPath, had = hadPath || k.sure, had || k.content == v.content && (k.sure || !v.sure)
			}
		}
		if f.Partial() {
			if !hadPath {
				continue // of a file that is no instruction file
			}
			// Some lines are no version to remember: they would take the place
			// of one.
		} else if i := slices.Index(known, v); i >= 0 {
			known = append(slices.Delete(known, i, i+1), v) // seen last
		} else if !had {
			// A pasted text that finds no room is a change in every call. The hub has
			// one alert for the version all the same.
			known, _ = remember(known, v)
		}
		if hadPath && !had {
			f.Flags = append(f.Flags, contextledger.FlagChanged)
		}
		out = append(out, models.FileSighting{Name: f.Name, HashVersion: contextledger.FilesVersion, Hash: raw(v.content), PathHash: raw(v.path),
			Flags: f.Flags, Confidence: string(f.Confidence)})
	}
	return out, known
}

// threadOf is the thread a call belongs to. The client declares the session id,
// so it counts only within the App and user.
func threadOf(c *Call) thread {
	return thread{c.Row.AppID, c.Row.UserID, c.Row.SessionID, c.Row.ThreadID}
}

// build makes the rows of a call from what is known of its thread. It returns
// them with what the thread's next calls need to know of this one.
func build(cfg *config, c *Call, heads []*head) (*Entry, *head, error) {
	req, err := contextledger.ReadRequest(c.Row.WireFormat, c.Request)
	if err != nil {
		return nil, nil, err
	}
	output, err := c.Response()
	if err != nil {
		return nil, nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, nil, err
	}
	key := cfg.key
	sent := digest(key, req)

	e := &Entry{Call: c.Row}
	call := &e.Call
	call.CallID = id[:]
	call.CalledAt = call.CalledAt.UTC().Truncate(time.Microsecond) // what Postgres keeps
	call.FPVersion, call.KeyID, call.TaxonomyVersionID = contextledger.FPVersion, int32(key.ID()), cfg.taxonomy
	call.StaticBlocks, call.MessageBlocks = len(req.Static), len(req.Messages)
	call.StaticSet, call.StaticDigest = raw(sent.staticSet), raw(sent.staticDigest)
	call.ChainHash, call.SettingsDigest = raw(sent.last()), raw(sent.settings)
	call.PromptCacheKey, call.PromptCacheKeyReceived = sent.cacheKey, sent.cacheKey
	call.CacheMarkers = req.Markers
	if c.Received != nil {
		// A body that can only be read after the gateway changed it leaves open
		// what the caller sent.
		req, err := contextledger.ReadRequest(c.Row.WireFormat, c.Received)
		if err != nil {
			return nil, nil, err
		}
		received := digest(key, req)
		call.PromptCacheKeyReceived = received.cacheKey
		call.StaticDigestReceived = unlessEqual(received.staticDigest, sent.staticDigest)
		call.ChainHashReceived = unlessEqual(received.last(), sent.last())
		call.SettingsDigestReceived = unlessEqual(received.settings, sent.settings)
	}

	// A call can get here after a later one of its thread: each is handed over by
	// a goroutine of its own. The later one is not its parent.
	heads = slices.DeleteFunc(slices.Clone(heads), func(h *head) bool { return h.calledAt.After(call.CalledAt) })

	// The rows of this call's kept blocks are those of others, so its tokens
	// must add up with theirs.
	input := call.UncachedTokens + call.CacheReadTokens + call.CacheWriteTokens
	from := origin(call, heads, &sent)
	if left := input - from.tokens(); left < 0 || left > 0 && from.whole(&sent) {
		from = base{}
	}
	call.Delta, call.StaticCallID, call.KeptBlocks = contextledger.DeltaFirst, call.CallID, from.kept
	if from.parent != nil {
		call.Delta = contextledger.DeltaRewrite
		if from.kept == len(from.parent.chain) {
			call.Delta = contextledger.DeltaAppend
		}
		call.ParentCallID = raw(from.parent.callID)
	}
	if from.static != nil {
		call.StaticCallID = raw(from.static.staticCallID)
	}

	tools := map[string]string{} // names by the ids of their calls
	for _, blocks := range [][]contextledger.Block{req.Messages, output} {
		for _, b := range blocks {
			if b.Kind == contextledger.KindToolCall && b.ToolID != "" {
				tools[b.ToolID] = b.Name
			}
		}
	}
	row := func(part contextledger.Part, i int, b contextledger.Block, fp contextledger.Hash) *models.LedgerBlock {
		tool := b.Name
		if tool == "" {
			tool = tools[b.ToolID]
		}
		category, ok := contextledger.Rule(part, b, tool)
		if !ok {
			category = contextledger.CategoryUnclassified
		}
		e.Blocks = append(e.Blocks, Block{Content: b, Tool: tool, LedgerBlock: models.LedgerBlock{
			CallID: call.CallID, CalledAt: call.CalledAt, Part: part, Ordinal: i,
			Kind: b.Kind, Role: b.Role, Name: b.Name, Fingerprint: raw(fp), Bytes: len(b.Body),
			CategoryID: category, Source: contextledger.SourceRule,
		}})
		out := &e.Blocks[len(e.Blocks)-1].LedgerBlock
		if b.ToolID != "" {
			ref := key.ToolRef(b.ToolID)
			out.ToolRef = ref[:]
		}
		return out
	}
	for i, b := range req.Static {
		if isMeta := b.Kind == contextledger.KindClientMeta; isMeta && !from.meta || !isMeta && from.static == nil {
			row(contextledger.PartStatic, i, b, sent.static[i])
		}
	}
	statics := len(e.Blocks)
	for i := from.kept; i < len(req.Messages); i++ {
		row(contextledger.PartInput, i, req.Messages[i], sent.messages[i]).ChainHash = raw(sent.chain[i])
	}

	next := &head{
		callID: id, calledAt: call.CalledAt, chain: sent.chain, meta: sent.meta, settings: sent.settings,
		staticSet: sent.staticSet, staticCallID: uuid.UUID(call.StaticCallID),
		vendor: call.Vendor, model: call.Model,
		messageTokens: make([]int64, 0, len(req.Messages)),
	}
	if from.static != nil {
		next.staticTokens = from.static.staticTokens
	}
	if from.parent != nil {
		next.messageTokens = append(next.messageTokens, from.parent.messageTokens[:from.kept]...)
		if from.meta {
			next.metaTokens = from.parent.metaTokens
		}
	}
	if err := inputTokens(e, next, from, req.Messages, statics, sent.messages[from.kept:], input-from.tokens()); err != nil {
		return nil, nil, err
	}
	output, shares := outputShares(c.Row.WireFormat, output, call.OutputTokens, call.ReasoningTokens)
	for i, b := range output {
		fp := key.Fingerprint(b)
		out := row(contextledger.PartOutput, i, b, fp)
		out.Tokens, out.Apportioned = int(shares[i].tokens), shares[i].apportioned
		next.output = append(next.output, outputBlock{fp, shares[i], b.Kind == contextledger.KindReasoning || b.Body == ""})
	}
	return e, next, nil
}

// digests are the hashes of a request.
type digests struct {
	static, messages []contextledger.Hash // fingerprints
	meta             []contextledger.Hash // those of the client_meta blocks
	chain            []contextledger.Hash // chain[i] covers messages 0 to i

	staticSet, staticDigest, settings contextledger.Hash
	cacheKey                          []byte // nil without a key
}

func digest(key *contextledger.Key, req *contextledger.Request) digests {
	var d digests
	var set []contextledger.Hash
	for _, b := range req.Static {
		fp := key.Fingerprint(b)
		d.static = append(d.static, fp)
		if b.Kind == contextledger.KindClientMeta {
			d.meta = append(d.meta, fp)
		} else {
			set = append(set, fp)
		}
	}
	d.messages = make([]contextledger.Hash, len(req.Messages))
	d.chain = make([]contextledger.Hash, len(req.Messages))
	var chain contextledger.Hash
	for i, b := range req.Messages {
		d.messages[i] = key.Fingerprint(b)
		chain = key.Chain(chain, d.messages[i])
		d.chain[i] = chain
	}
	d.staticSet, d.staticDigest = key.StaticSet(set), key.StaticDigest(req.StaticElements)
	d.settings = key.Settings(req.Settings)
	if req.PromptCacheKey != "" {
		d.cacheKey = raw(key.PromptCacheKey(req.PromptCacheKey))
	}
	return d
}

func (d *digests) last() (h contextledger.Hash) {
	if n := len(d.chain); n > 0 {
		h = d.chain[n-1]
	}
	return h
}

func raw(h [16]byte) []byte { return h[:] }

func unlessEqual(received, sent contextledger.Hash) []byte {
	if received == sent {
		return nil
	}
	return raw(received)
}
