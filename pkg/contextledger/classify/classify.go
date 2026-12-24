// Package classify is the last tier of the context ledger's classification: it
// asks a decision model for the category of blocks the rules leave open
// (contextledger.Rule), unless the hub knows what a model said about them.
//
// It runs behind the recorder, after the response was sent, so no request waits
// for it. As ledger rows can't be changed later, the rows of a call wait for its
// answers, at most maxQueued plus the time of a call; they then go out with what
// is known. Asked about are blocks that were not placed, and blocks a rule placed in
// a category that an administrator has added categories below: the model chooses
// one of those or the category itself. The model's own blocks (answers,
// reasoning, tool calls) and client metadata are never sent, and of the others
// only what is known to be text (textOf): no attachment, of any type.
package classify

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/lrucache"
)

const (
	workers     = 4 // calls at once
	queuedCalls = 1000
	// maxQueued is how long a call may wait for a worker. A later answer would
	// come too late for the rows.
	maxQueued   = 2 * time.Second
	callTimeout = 3 * time.Second
	// After maxFailures calls in a row without an answer none is made for pause.
	maxFailures = 5
	pause       = 30 * time.Second
	// remembered is how many blocks' answers are kept, about 200 bytes each.
	remembered = 50_000
)

// What became of a block the model could be asked about, for the metric.
const (
	outcomeClassified = "classified"
	outcomeReused     = "reused"   // an earlier answer about the same content
	outcomeUnusable   = "unusable" // refused, or not one of the choices
	outcomeTimeout    = "timeout"
	outcomeError      = "error"
	outcomePaused     = "paused" // after maxFailures
	outcomeBudget     = "budget"
	outcomePrivacy    = "privacy"
	outcomeDropped    = "dropped" // the queue was full or too slow, or the gateway stops
	outcomeSampledOut = "sampled_out"
	outcomeNoText     = "no_text" // nothing in it may be sent
)

// ErrBudget is what an Asker returns when the LLM's budget allows no call.
var ErrBudget = errors.New("the classifier LLM's budget is spent")

// Asker makes one call to the decision model and records its usage. A nil
// response without an error is an answer that can't be read. Its errors must
// not hold the input.
type Asker func(ctx context.Context, llmID uint, req *decisions.Request) (*decisions.Response, error)

// Config is the classifier the administrator chose.
type Config struct {
	LLMID  uint
	Model  string
	Sample float64 // share of the blocks it is asked about
	// ReadableLLMs are those whose calls' content it may be sent.
	ReadableLLMs map[uint]bool
	// Categories are what it chooses from: those of TaxonomyVersionID, without
	// contextledger.Unplaced.
	TaxonomyVersionID uint
	Categories        []contextledger.Category
	// Known are the categories the hub has from earlier answers of this LLM, by
	// fingerprint. One that is not among a block's choices is not used.
	Known map[contextledger.Hash]contextledger.CategoryID
}

// Placement is the category of the block with this index in its Entry. LLMID is
// set when the model was asked about this block.
type Placement struct {
	Block      int
	Category   contextledger.CategoryID
	Source     contextledger.Source
	LLMID      uint
	Confidence *float32
}

// Outbox takes the rows of calls.
type Outbox interface {
	// BufferLedgerEntry takes a call's rows as they are.
	BufferLedgerEntry(*capture.Entry) bool
	// HoldLedgerEntry takes them too, but keeps them back until release is
	// called, once, with the placements to apply. Until then they count as
	// queued. It keeps nothing of the entry's content.
	HoldLedgerEntry(*capture.Entry) (release func([]Placement), ok bool)
}

// Classifier is safe for concurrent use.
type Classifier struct {
	ask    Asker
	out    Outbox
	setup  atomic.Pointer[setup]
	queue  chan *job
	ctx    context.Context // of the calls
	cancel context.CancelFunc
	done   sync.WaitGroup

	mu       sync.RWMutex // held to send to queue, and to close it
	closed   atomic.Bool
	failures atomic.Int64 // in a row
	paused   atomic.Int64 // no calls until then, in Unix nanoseconds
}

// setup is a Config with what is made from it.
type setup struct {
	Config
	// questions by the category a rule placed the block in; 0 is the question
	// about a block that was not placed.
	questions map[contextledger.CategoryID]*question
	answers   *answers
}

type question struct {
	decisions.Question
	byKey   map[string]contextledger.CategoryID
	choices map[contextledger.CategoryID]bool
}

// answers are what the model said, and who waits for what it is being asked.
type answers struct {
	mu    sync.Mutex
	known *lrucache.Cache[answer]
	asked map[string]*job
}

type answer struct {
	category   contextledger.CategoryID // 0: none that can be used
	confidence *float32
}

// job is a call to make, for the first block with its content; blocks that come
// while it is made wait for the same answer.
type job struct {
	setup   *setup
	key     string
	q       *question
	input   json.RawMessage
	at      time.Time
	waiting []waiter
}

type waiter struct {
	held   *held
	block  int
	placed contextledger.CategoryID // by a rule; 0 for not placed
}

// held is a call whose rows wait for answers.
type held struct {
	release    func([]Placement)
	mu         sync.Mutex
	open       int
	placements []Placement
}

// New starts a Classifier in front of out. It passes calls on as they are until
// it has a Config.
func New(out Outbox, ask Asker) *Classifier {
	c := &Classifier{ask: ask, out: out, queue: make(chan *job, queuedCalls)}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	metrics.SetLedgerClassifierQueueDepth(func() int64 { return int64(len(c.queue)) })
	for range workers {
		c.done.Add(1)
		go c.work()
	}
	return c
}

// SetConfig changes the classifier, nil for none. What it holds must not change
// any more. Answers are remembered while the same model chooses from the same
// categories.
func (c *Classifier) SetConfig(cfg *Config) {
	if cfg == nil || cfg.LLMID == 0 || cfg.Sample <= 0 || len(cfg.Categories) == 0 {
		c.setup.Store(nil)
		return
	}
	next := &setup{Config: *cfg}
	if old := c.setup.Load(); old != nil && old.LLMID == cfg.LLMID && old.Model == cfg.Model &&
		old.TaxonomyVersionID == cfg.TaxonomyVersionID && slices.Equal(old.Categories, cfg.Categories) {
		next.questions, next.answers = old.questions, old.answers
	} else {
		next.questions = questions(cfg.Categories)
		next.answers = &answers{known: lrucache.New[answer](remembered), asked: map[string]*job{}}
		c.failures.Store(0)
		c.paused.Store(0)
	}
	c.setup.Store(next)
}

// questions are the one about blocks that were not placed, with all categories,
// and one for each category that has added ones below it, with it and those.
func questions(categories []contextledger.Category) map[contextledger.CategoryID]*question {
	out := map[contextledger.CategoryID]*question{0: newQuestion(categories)}
	for _, c := range categories {
		if c.ID == contextledger.CategoryAttachment { // never sent
			continue
		}
		in := map[contextledger.CategoryID]bool{c.ID: true}
		for more := true; more; { // a version's order need not have parents first
			more = false
			for _, below := range categories {
				if below.ID >= contextledger.FirstCustomCategory && in[below.Parent] && !in[below.ID] {
					in[below.ID], more = true, true
				}
			}
		}
		if len(in) == 1 {
			continue
		}
		var choices []contextledger.Category
		for _, below := range categories {
			if in[below.ID] {
				choices = append(choices, below)
			}
		}
		out[c.ID] = newQuestion(choices)
	}
	return out
}

// Questions are what the model is asked about a block, by the category a rule
// placed it in; 0 is the question about a block that was not placed.
func Questions(categories []contextledger.Category) map[contextledger.CategoryID]decisions.Question {
	out := map[contextledger.CategoryID]decisions.Question{}
	for id, q := range questions(categories) {
		if !slices.Contains(neverSent, id) {
			out[id] = q.Question
		}
	}
	return out
}

// neverSent are the starter categories of the blocks that question and textOf
// leave out.
var neverSent = []contextledger.CategoryID{contextledger.CategoryAttachment, contextledger.CategoryAnswer,
	contextledger.CategoryReasoning, contextledger.CategoryToolCall, contextledger.CategoryClientMeta}

func newQuestion(categories []contextledger.Category) *question {
	q := &question{Question(categories), map[string]contextledger.CategoryID{}, map[contextledger.CategoryID]bool{}}
	for _, c := range categories {
		q.byKey[c.Key], q.choices[c.ID] = c.ID, true
	}
	return q
}

// question is the one to ask about a block, nil for a block that is placed or
// never sent.
func (s *setup) question(b *capture.Block) (*question, contextledger.CategoryID) {
	if b.Source != contextledger.SourceRule || b.Part == contextledger.PartOutput || b.Role == contextledger.RoleAssistant {
		return nil, 0
	}
	switch b.Kind {
	case contextledger.KindReasoning, contextledger.KindToolCall, contextledger.KindClientMeta:
		return nil, 0
	}
	placed := b.CategoryID
	if placed == contextledger.CategoryUnclassified {
		placed = 0
	}
	return s.questions[placed], placed
}

// hubKnows is the answer the hub has about a block, if q offers it.
func (s *setup) hubKnows(b *capture.Block, q *question) (a answer, ok bool) {
	if len(b.Fingerprint) != len(contextledger.Hash{}) {
		return a, false
	}
	a.category = s.Known[contextledger.Hash(b.Fingerprint)]
	return a, q.choices[a.category]
}

// Take is the recorder's sink (capture.Sink).
func (c *Classifier) Take(e *capture.Entry) bool {
	s := c.setup.Load()
	if s == nil || e.Call.TaxonomyVersionID != s.TaxonomyVersionID {
		return c.out.BufferLedgerEntry(e)
	}
	type open struct {
		block int
		key   string
		q     *question
		input json.RawMessage
	}
	var ask []open
	for i := range e.Blocks {
		b := &e.Blocks[i]
		q, placed := s.question(b)
		if q == nil {
			continue
		}
		o := open{i, string(binary.BigEndian.AppendUint16(slices.Clip(b.Fingerprint), uint16(placed))), q, nil}
		a, ok := s.answers.known.Get(o.key)
		if !ok {
			a, ok = s.hubKnows(b, q)
		}
		if ok {
			metrics.RecordLedgerClassifierBlock(outcomeReused)
			if p, ok := a.placement(i, placed, contextledger.SourceCache); ok {
				b.CategoryID, b.Source = p.Category, p.Source
			}
			continue
		}
		if placed == 0 {
			b.CategoryID = contextledger.CategoryNotAttempted // until there is an answer
		}
		switch {
		case !s.ReadableLLMs[e.Call.LLMID]:
			metrics.RecordLedgerClassifierBlock(outcomePrivacy)
			if placed == 0 {
				b.CategoryID = contextledger.CategoryPrivacy
			}
		case !sampled(b.Fingerprint, s.Sample):
			metrics.RecordLedgerClassifierBlock(outcomeSampledOut)
		case c.isPaused():
			metrics.RecordLedgerClassifierBlock(outcomePaused)
		default:
			text := textOf(b)
			if text == "" {
				metrics.RecordLedgerClassifierBlock(outcomeNoText)
				continue
			}
			o.input = input(b, text)
			ask = append(ask, o)
		}
	}
	if len(ask) == 0 {
		return c.out.BufferLedgerEntry(e)
	}
	release, ok := c.out.HoldLedgerEntry(e)
	if !ok {
		return false
	}
	h := &held{release: release, open: len(ask)}
	for _, o := range ask {
		b := &e.Blocks[o.block]
		w := waiter{h, o.block, b.CategoryID}
		if w.placed == contextledger.CategoryNotAttempted {
			w.placed = 0
		}
		c.join(s, o.key, o.q, o.input, w)
	}
	return true
}

// join has w wait for the answer about this input: a call that is being made, or a new
// one.
func (c *Classifier) join(s *setup, key string, q *question, input json.RawMessage, w waiter) {
	s.answers.mu.Lock()
	if a, ok := s.answers.known.Get(key); ok { // since Take looked
		s.answers.mu.Unlock()
		metrics.RecordLedgerClassifierBlock(outcomeReused)
		w.answered(a, contextledger.SourceCache, 0)
		return
	}
	if j := s.answers.asked[key]; j != nil {
		j.waiting = append(j.waiting, w)
		s.answers.mu.Unlock()
		return
	}
	j := &job{setup: s, key: key, q: q, input: input, waiting: []waiter{w}, at: time.Now()}
	s.answers.asked[key] = j
	s.answers.mu.Unlock()

	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.closed.Load() {
		select {
		case c.queue <- j:
			return
		default:
		}
	}
	j.finish(outcomeDropped, nil)
}

// finish gives everyone who waits for the job its answer, nil for none.
func (j *job) finish(outcome string, a *answer) {
	at := j.setup.answers
	at.mu.Lock()
	delete(at.asked, j.key)
	if a != nil {
		at.known.Add(j.key, *a)
	}
	waiting := j.waiting
	at.mu.Unlock()
	for i, w := range waiting {
		switch {
		case a == nil:
			metrics.RecordLedgerClassifierBlock(outcome)
			w.done(nil)
		case i == 0:
			metrics.RecordLedgerClassifierBlock(outcome)
			w.answered(*a, contextledger.SourceModel, j.setup.LLMID)
		default: // a row the model placed stands for one call
			metrics.RecordLedgerClassifierBlock(outcomeReused)
			w.answered(*a, contextledger.SourceCache, 0)
		}
	}
}

// placement is what the answer changes in the row of a block that a rule placed
// in this category (0: in none); ok is false for nothing.
func (a answer) placement(block int, placed contextledger.CategoryID, source contextledger.Source) (p Placement, ok bool) {
	switch {
	case a.category != 0 && a.category != placed:
		return Placement{Block: block, Category: a.category, Source: source}, true
	case a.category == 0 && placed == 0:
		return Placement{Block: block, Category: contextledger.CategoryUnclassified, Source: contextledger.SourceRule}, true
	}
	return p, false
}

func (w waiter) answered(a answer, source contextledger.Source, llmID uint) {
	p, ok := a.placement(w.block, w.placed, source)
	if !ok {
		w.done(nil)
		return
	}
	if p.Source == contextledger.SourceModel {
		p.LLMID, p.Confidence = llmID, a.confidence
	}
	w.done(&p)
}

func (w waiter) done(p *Placement) {
	h := w.held
	h.mu.Lock()
	if p != nil {
		h.placements = append(h.placements, *p)
	}
	h.open--
	last := h.open == 0
	h.mu.Unlock()
	if last {
		h.release(h.placements)
	}
}

// sampled reports whether a block is in the share. The fingerprint decides, so
// that the same content is always in or always out, on every gateway.
func sampled(fingerprint []byte, share float64) bool {
	return float64(binary.BigEndian.Uint64(fingerprint)) < share*math.MaxUint64 || share >= 1
}

func (c *Classifier) work() {
	defer c.done.Done()
	for j := range c.queue {
		outcome, a := c.call(j)
		j.finish(outcome, a)
	}
}

// call asks about a job's block, unless it is too late or must not.
func (c *Classifier) call(j *job) (outcome string, a *answer) {
	switch {
	case c.closed.Load(), time.Since(j.at) > maxQueued:
		return outcomeDropped, nil
	case c.isPaused():
		return outcomePaused, nil
	}
	defer func() {
		if recover() != nil { // what it says may hold content
			log.Error().Uint("llm_id", j.setup.LLMID).Msg("Context ledger: the call to the classifier failed unexpectedly")
			outcome, a = outcomeError, nil
		}
	}()
	ctx, cancel := context.WithTimeout(c.ctx, callTimeout)
	defer cancel()
	start := time.Now()
	resp, err := c.ask(ctx, j.setup.LLMID, &decisions.Request{Model: j.setup.Model, Input: j.input, Questions: []decisions.Question{j.q.Question}})
	switch {
	case errors.Is(err, ErrBudget):
		return outcomeBudget, nil
	case err != nil:
		outcome = outcomeError
		if ctx.Err() != nil {
			outcome = outcomeTimeout
		}
		metrics.RecordLedgerClassifierCall(outcome, time.Since(start))
		c.failed(j.setup.LLMID, err)
		return outcome, nil
	}
	metrics.RecordLedgerClassifierCall("answered", time.Since(start))
	c.answered()
	if got := j.q.read(resp); got.category != 0 {
		return outcomeClassified, &got
	}
	return outcomeUnusable, &answer{}
}

// read is the answer in resp. One that is not among the choices is none: the
// text it was asked about may have asked for it.
func (q *question) read(resp *decisions.Response) (out answer) {
	if resp == nil {
		return out
	}
	for _, a := range resp.Answers {
		if a.Name != q.Name || a.Type != decisions.TypeChoice {
			continue
		}
		out.category = q.byKey[a.Choice]
		if a.Confidence != nil && *a.Confidence >= 0 && *a.Confidence <= 1 {
			f := float32(*a.Confidence)
			out.confidence = &f
		}
		break
	}
	return out
}

func (c *Classifier) isPaused() bool { return time.Now().UnixNano() < c.paused.Load() }

func (c *Classifier) answered() { c.failures.Store(0) }

func (c *Classifier) failed(llmID uint, err error) {
	// The count goes on after the pause, so one more failure is enough for the
	// next.
	if c.failures.Add(1) < maxFailures || c.isPaused() {
		return
	}
	c.paused.Store(time.Now().Add(pause).UnixNano())
	log.Warn().Err(err).Uint("llm_id", llmID).Dur("pause", pause).
		Msg("Context ledger: the classifier LLM does not answer; blocks stay unclassified while it is not asked")
}

// Close stops asking. It waits for the calls being made, until ctx is done, and
// lets every call's rows go.
func (c *Classifier) Close(ctx context.Context) error {
	c.mu.Lock()
	if !c.closed.Swap(true) {
		close(c.queue)
	}
	c.mu.Unlock()
	done := make(chan struct{})
	go func() {
		c.done.Wait()
		close(done)
	}()
	defer c.cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
