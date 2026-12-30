package capture

import (
	"container/list"
	"slices"
	"time"
	"unsafe"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// maxHeads is how many calls are remembered of a thread. A harness branches off
// a thread for a call of its own, such as Claude Code's prompt suggestions, and
// the next call continues the thread from before it.
const maxHeads = 4

type thread struct {
	app, user   uint
	session, id string
}

// head is what is remembered of a call.
type head struct {
	callID       uuid.UUID
	calledAt     time.Time
	chain        []contextledger.Hash // chain[i] covers messages 0 to i
	meta         []contextledger.Hash
	staticSet    contextledger.Hash
	staticCallID uuid.UUID // the call with the rows of the static blocks
	settings     contextledger.Hash

	vendor, model string
	// The tokens of the call's blocks: of its messages 0 to i, of the static
	// blocks without the client_meta ones, and of those. They add up to its input.
	messageTokens            []int64
	staticTokens, metaTokens int64
	output                   []outputBlock
	shares                   bool // chain and messageTokens are a later call's
}

// outputBlock is a block of a response, to know it when it comes back as input.
type outputBlock struct {
	fingerprint contextledger.Hash
	share
	optional bool // it need not come back: reasoning, or tokens without a block
}

// size leaves out what the call shares with a later one.
func (h *head) size() int64 {
	n := int64(unsafe.Sizeof(*h)) + int64(len(h.vendor)+len(h.model)) +
		int64(cap(h.meta))*int64(unsafe.Sizeof(contextledger.Hash{})) + int64(cap(h.output))*int64(unsafe.Sizeof(outputBlock{}))
	if !h.shares {
		n += int64(cap(h.chain))*int64(unsafe.Sizeof(contextledger.Hash{})) + int64(cap(h.messageTokens))*8
	}
	return n
}

// share lets h use the hashes and tokens of next, a later call of its thread,
// when that has the same for all of h's messages. A thread's calls mostly do, and
// h is forgotten before next.
func (h *head) share(next *head) {
	n := len(h.chain)
	if n == 0 || n > len(next.chain) || h.chain[n-1] != next.chain[n-1] || !slices.Equal(h.messageTokens, next.messageTokens[:n]) {
		return
	}
	h.chain, h.messageTokens, h.shares = next.chain[:n:n], next.messageTokens[:n:n], true
}

// keptTokens is what the first n messages of the call take.
func (h *head) keptTokens(n int) int64 {
	if n == 0 {
		return 0
	}
	return h.messageTokens[n-1]
}

// state holds the last calls of the threads used last, within a number of
// bytes. A thread it dropped starts again with a first call.
type state struct {
	max, bytes int64
	threads    map[thread]*list.Element // of *remembered
	order      *list.List               // the one used last is in front
}

type remembered struct {
	thread thread
	heads  []*head // the last call is first
	files  []knownFile
}

// threadOverhead is about what a thread takes besides its heads and ids: the
// struct twice (the map has it too), a list element, map and slice slots.
const threadOverhead = 320

func (r *remembered) size() int64 {
	n := int64(threadOverhead+len(r.thread.session)+len(r.thread.id)) + int64(cap(r.files))*int64(unsafe.Sizeof(knownFile{}))
	for _, h := range r.heads {
		n += h.size()
	}
	return n
}

func newState(max int64) *state {
	s := &state{max: max}
	s.clear()
	return s
}

func (s *state) clear() {
	s.bytes, s.threads, s.order = 0, map[thread]*list.Element{}, list.New()
}

func (s *state) get(t thread) []*head {
	if e := s.threads[t]; e != nil {
		return e.Value.(*remembered).heads
	}
	return nil
}

func (s *state) add(t thread, h *head) {
	e := s.threads[t]
	if e == nil {
		e = s.order.PushFront(&remembered{thread: t})
		s.threads[t] = e
	} else {
		s.bytes -= e.Value.(*remembered).size()
		s.order.MoveToFront(e)
	}
	r := e.Value.(*remembered)
	for _, old := range r.heads {
		old.share(h)
	}
	r.heads = slices.Insert(r.heads, 0, h)
	if len(r.heads) > maxHeads {
		r.heads = slices.Delete(r.heads, maxHeads, len(r.heads))
	}
	s.bytes += r.size()
	s.evict()
}

// files are the versions of instruction files a thread had.
func (s *state) files(t thread) []knownFile {
	if e := s.threads[t]; e != nil {
		return e.Value.(*remembered).files
	}
	return nil
}

// setFiles replaces them, if the thread is still remembered.
func (s *state) setFiles(t thread, files []knownFile) {
	e := s.threads[t]
	if e == nil {
		return
	}
	r := e.Value.(*remembered)
	s.bytes -= r.size()
	r.files = files
	s.bytes += r.size()
	s.evict()
}

// evict forgets the threads used longest ago until the others fit.
func (s *state) evict() {
	for s.bytes > s.max {
		last := s.order.Back()
		old := s.order.Remove(last).(*remembered)
		delete(s.threads, old.thread)
		s.bytes -= old.size()
	}
}

// parentOf is the call a request with this chain continues, and how many of its
// message blocks they share. That is the longest call the request has all of,
// as the tokens of what was added to it are then exact; without one, the call
// it shares most with. nil when it shares nothing.
func parentOf(heads []*head, chain []contextledger.Hash) (parent *head, kept int) {
	whole := false
	for _, h := range heads {
		n := shared(h.chain, chain)
		isWhole := n == len(h.chain)
		if n > 0 && (isWhole && !whole || isWhole == whole && n > kept) {
			parent, kept, whole = h, n, isWhole
		}
	}
	return parent, kept
}

// shared is how many blocks two chains have in common. A chain hash covers all
// before it, so the last equal one is found by halving.
func shared(a, b []contextledger.Hash) int {
	lo, hi := 0, min(len(a), len(b))
	for lo < hi {
		if mid := (lo + hi + 1) / 2; a[mid-1] == b[mid-1] {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// base is what a request has in common with earlier calls of its thread: the
// blocks that get no row again.
type base struct {
	parent *head // the call it continues, nil for none
	kept   int   // how many of the parent's messages it starts with
	meta   bool  // it has the parent's client_meta blocks
	static *head // a call with the same static blocks, nil for none
}

// origin finds the base of a call. Another model counts tokens in another way,
// so only calls to the same one are a base.
func origin(call *models.LedgerCall, heads []*head, sent *digests) (b base) {
	var same []*head
	for _, h := range heads {
		if h.vendor == call.Vendor && h.model == call.Model {
			same = append(same, h)
		}
	}
	if b.parent, b.kept = parentOf(same, sent.chain); b.parent == nil {
		return b
	}
	b.meta = slices.Equal(b.parent.meta, sent.meta)
	// The parent first: with its own static blocks its tokens add up exactly.
	for _, h := range append([]*head{b.parent}, same...) {
		if h.staticSet == sent.staticSet {
			b.static = h
			break
		}
	}
	return b
}

// tokens is what the blocks of the base take.
func (b base) tokens() (n int64) {
	if b.static != nil {
		n = b.static.staticTokens
	}
	if b.parent != nil {
		if n += b.parent.keptTokens(b.kept); b.meta {
			n += b.parent.metaTokens
		}
	}
	return n
}

// whole reports whether the request has nothing besides its base.
func (b base) whole(sent *digests) bool {
	return b.static != nil && b.kept == len(sent.chain) && (b.meta || len(sent.meta) == 0)
}
