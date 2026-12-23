package capture

import (
	"container/list"
	"slices"
	"time"
	"unsafe"

	"github.com/google/uuid"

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
}

func (h *head) size() int64 {
	return int64(unsafe.Sizeof(*h)) + int64(cap(h.chain)+cap(h.meta))*int64(unsafe.Sizeof(contextledger.Hash{}))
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
}

// threadOverhead is about what a thread takes besides its heads and ids: the
// struct twice (the map has it too), a list element, map and slice slots.
const threadOverhead = 320

func (r *remembered) size() int64 {
	n := int64(threadOverhead + len(r.thread.session) + len(r.thread.id))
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
	r.heads = slices.Insert(r.heads, 0, h)
	if len(r.heads) > maxHeads {
		r.heads = slices.Delete(r.heads, maxHeads, len(r.heads))
	}
	s.bytes += r.size()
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
