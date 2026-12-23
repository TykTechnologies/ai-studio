package engine

import (
	"strings"
	"sync"
)

// StreamChecks is how much of a stream's text each guardrail has checked, by
// filter ID. A shadow guardrail's checks end on their own, so it is safe for
// concurrent use. The methods of a nil *StreamChecks note nothing.
type StreamChecks struct {
	mu      sync.Mutex
	filters map[uint]streamCheck
}

// streamCheck counts bytes from the start of the text.
type streamCheck struct {
	begun int  // covered by a check that has begun and has not failed
	done  int  // covered by a check that was done
	sent  int  // what the client was sent, once ended
	ended bool // the stream was cut short, and its last check found nothing new
}

func (c *StreamChecks) update(id uint, f func(*streamCheck)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.filters == nil {
		c.filters = map[uint]streamCheck{}
	}
	s := c.filters[id]
	f(&s)
	c.filters[id] = s
}

// Begin notes that a check of text begins.
func (c *StreamChecks) Begin(id uint, text string) {
	c.update(id, func(s *streamCheck) { s.begun = len(text) })
}

// Done notes that a check of text was done.
func (c *StreamChecks) Done(id uint, text string) {
	c.update(id, func(s *streamCheck) { s.done = max(s.done, len(text)) })
}

// Rest reports whether sent, all the client was sent of a stream cut short,
// has text that no check covers.
func (c *StreamChecks) Rest(id uint, sent string) (unchecked bool) {
	c.update(id, func(s *streamCheck) {
		if unchecked = textAfter(sent, s.begun); !unchecked {
			s.sent, s.ended = len(sent), true
		}
	})
	return unchecked
}

// Failed notes that a check of text could not be done. It reports whether
// text of the answer stays unchecked for it: after the last check of a stream
// (final), or when that has come and gone in the meantime. Until then a later
// check makes up for it.
func (c *StreamChecks) Failed(id uint, text string, final bool) (unchecked bool) {
	c.update(id, func(s *streamCheck) {
		switch {
		case final:
			s.begun = max(s.begun, len(text)) // it is not tried again
			unchecked = textAfter(text, s.done)
		case s.begun != len(text):
			// Another check covers it, or it had not begun.
		case s.ended:
			unchecked = textAfter(text[:min(s.sent, len(text))], s.done)
		default:
			s.begun = s.done
		}
	})
	return unchecked
}

// textAfter reports whether text has more than blanks after its first n bytes.
func textAfter(text string, n int) bool {
	return strings.TrimSpace(text[min(n, len(text)):]) != ""
}
