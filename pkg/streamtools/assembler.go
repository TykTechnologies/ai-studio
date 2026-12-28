package streamtools

import (
	"cmp"
	"errors"
)

var (
	ErrTooManyCalls = errors.New("streamed tool call count exceeds limit")
	ErrTooMuchData  = errors.New("streamed tool call data exceeds limit")
)

// Call owns one identity and the consumer's storage. The decoder keeps a
// builder, while inspection and tracing apply their own retention policies.
type Call[T any] struct {
	ID, Name, Type string
	Value          T
	previous       *Call[T]
	indexed        bool
	boundary       Boundary
}

type slot struct{ choice, index int }

// Assembler matches fragments within one response. Its zero value is ready
// to use. Calls are stable pointers in first-seen order, never indexed by
// untrusted provider values. Limit is the response budget in bytes.
type Assembler[T any] struct {
	Limit int
	calls []*Call[T]
	index map[slot]*Call[T]
	last  map[int]*Call[T]
	bytes int
}

func (s *Assembler[T]) Calls() []*Call[T] { return s.calls }

// FinishChoice visits just the open calls in one choice, once. Consumers
// initialize Value when Add first returns a call. Other choices stay open.
func (s *Assembler[T]) FinishChoice(choice int, finish func(T)) {
	for c := s.last[choice]; c != nil; c = c.previous {
		finish(c.Value)
	}
	delete(s.last, choice)
}

// Add returns the call to which the consumer should append d.Arguments.
// Empty continuations return nil. On error the batch is unchanged. A non-nil
// call on error identifies an existing partial result to mark unavailable.
func (s *Assembler[T]) Add(choice int, idx Index, d Fragment) (*Call[T], error) {
	if d == (Fragment{}) {
		return nil, nil
	}
	key := slot{choice, idx.Value}
	c := s.last[choice]
	if idx.Set {
		if match := s.index[key]; c != nil && (match != nil || c.indexed) {
			c = match
		}
		// Otherwise the opening omitted its index. Bind it on the first
		// compatible continuation, without stealing a different call's ID.
		if c != nil && !c.indexed && c.ID != "" && d.ID != "" && c.ID != d.ID {
			c = nil
		}
	}
	if c != nil {
		next, err := c.boundary.Next(Fragment{ID: c.ID, Name: c.Name, Type: c.Type}, d)
		if err != nil {
			return c, err
		}
		if next {
			c = nil
		}
	}
	fresh := c == nil
	if fresh {
		if len(s.calls) >= MaxCalls {
			return nil, ErrTooManyCalls
		}
		c = &Call[T]{previous: s.last[choice]}
	}
	added := len(d.Arguments)
	if c.ID == "" {
		added += len(d.ID)
	}
	if c.Name == "" {
		added += len(d.Name)
	}
	if c.Type == "" {
		added += len(d.Type)
	}
	if added > cmp.Or(s.Limit, DefaultMaxBytes)-s.bytes {
		if fresh {
			return nil, ErrTooMuchData
		}
		return c, ErrTooMuchData
	}
	s.bytes += added
	if fresh {
		if s.last == nil {
			s.last = make(map[int]*Call[T])
		}
		s.last[choice] = c
		s.calls = append(s.calls, c)
	}
	if idx.Set && !c.indexed {
		if s.index == nil {
			s.index = make(map[slot]*Call[T])
		}
		c.indexed = true
		s.index[key] = c
	}
	c.ID = cmp.Or(c.ID, d.ID)
	c.Name = cmp.Or(c.Name, d.Name)
	c.Type = cmp.Or(c.Type, d.Type)
	c.boundary.Append(d.Arguments)
	return c, nil
}
