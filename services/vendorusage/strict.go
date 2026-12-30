package vendorusage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// value is a value of a vendor's answer that has to be there with its type.
// encoding/json alone reads a missing or renamed one as zero.
type value[T any] struct {
	v         T
	set, null bool
	bad       bool // of another type
}

func (f *value[T]) UnmarshalJSON(data []byte) error {
	f.set = true
	if bytes.Equal(data, []byte("null")) {
		f.null = true
		return nil
	}
	f.bad = json.Unmarshal(data, &f.v) != nil
	return nil
}

// shape collects what is wrong with an answer.
type shape struct{ err error }

func (s *shape) fail(format string, args ...any) {
	if s.err == nil {
		s.err = fmt.Errorf("the answer is not as expected: "+format, args...)
	}
}

// must returns the value. optional also takes null.
func must[T any](s *shape, f value[T], name string) T {
	if f.null {
		s.fail("%s is null", name)
	}
	return optional(s, f, name)
}

func optional[T any](s *shape, f value[T], name string) T {
	switch {
	case !f.set:
		s.fail("%s is missing", name)
	case f.bad:
		s.fail("%s has another type", name)
	}
	return f.v
}

func decode(body []byte, into any) error {
	if err := json.Unmarshal(body, into); err != nil || bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		return errors.New("the answer is not the expected JSON")
	}
	return nil
}
