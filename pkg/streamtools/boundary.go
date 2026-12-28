// Package streamtools identifies call boundaries in OpenAI-compatible streams.
// The decoder and the proxy's inspection path must agree on which fragments
// belong together, even when a provider reuses a tool index.
package streamtools

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// DefaultMaxBytes is the gateway default for one response.
const DefaultMaxBytes = 50 << 20

type maxBytesKey struct{}

// WithMaxBytes passes the configured response budget to a streaming driver.
func WithMaxBytes(ctx context.Context, limit int) context.Context {
	return context.WithValue(ctx, maxBytesKey{}, limit)
}

// MaxBytes also covers direct driver users without a gateway.
func MaxBytes(ctx context.Context) int {
	if n, ok := ctx.Value(maxBytesKey{}).(int); ok && n > 0 {
		return n
	}
	return DefaultMaxBytes
}

// MaxCalls bounds the per-response bookkeeping even for calls without arguments.
const MaxCalls = 4096

// Index distinguishes zero from an omitted or unusable index. An unfamiliar
// index representation must not discard the rest of a valid stream frame.
type Index struct {
	Value int
	Set   bool
}

func (i *Index) UnmarshalJSON(raw []byte) error {
	*i = Index{}
	s := string(raw)
	if len(s) >= 2 && s[0] == '"' {
		s = s[1 : len(s)-1]
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		*i = Index{n, true}
	} else if n, err := strconv.ParseFloat(s, 64); err == nil && n >= 0 && n <= 1<<53-1 && float64(int(n)) == n {
		*i = Index{int(n), true}
	}
	return nil
}

func (i Index) MarshalJSON() ([]byte, error) {
	if !i.Set {
		return []byte("null"), nil
	}
	return strconv.AppendInt(nil, int64(i.Value), 10), nil
}

// Boundary tracks nesting across fragments, including escapes and quotes.
// This detects a fresh object or array without re-parsing the previous
// arguments. It does not validate the JSON or store the arguments.
type Boundary struct {
	depth                    int
	quoted, escaped, started bool
}

func (b *Boundary) Append(part string) {
	for i := 0; i < len(part); i++ {
		switch {
		case b.escaped:
			b.escaped = false
		case b.quoted && part[i] == '\\':
			b.escaped = true
		case part[i] == '"':
			b.quoted = !b.quoted
		case b.quoted:
			continue
		case part[i] == '{' || part[i] == '[':
			b.started = true
			b.depth++
		case part[i] == '}' || part[i] == ']':
			if b.depth > 0 {
				b.depth--
			}
		}
	}
}

// Fragment carries only the fields used for call assembly.
type Fragment struct{ ID, Name, Type, Arguments string }

// Next reports whether an incoming delta opens a separate call on this
// index. A changed identity during an unfinished value is a conflict.
func (b *Boundary) Next(previous, incoming Fragment) (bool, error) {
	id, name := previous.ID, previous.Name
	nextID, nextName := incoming.ID, incoming.Name
	complete := b.depth == 0 && !b.quoted
	if id != "" && nextID != "" && id != nextID {
		if !complete {
			return false, errors.New("streamed tool call changed id")
		}
		return true, nil
	}
	if name != "" && nextName != "" && name != nextName {
		if !complete || id != "" && id == nextID {
			return false, errors.New("streamed tool call changed function name")
		}
		return true, nil
	}
	if !complete || name == "" || (id != "" && id == nextID) {
		return false, nil
	}
	// Repeated metadata and empty trailing deltas alone never split a call.
	// A new typed ID can arrive before the next name on an ID-less stream.
	if id == "" && nextID != "" && incoming.Type != "" && nextName == "" {
		return true, nil
	}
	part := strings.TrimLeft(incoming.Arguments, " \t\r\n")
	return b.started && len(part) > 0 && (part[0] == '{' || part[0] == '['), nil
}
