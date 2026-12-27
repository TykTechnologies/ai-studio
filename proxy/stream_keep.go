package proxy

import (
	"compress/gzip"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/andybalholm/brotli"
)

// DefaultMaxResponseBytes is the most the gateway keeps of one answer when
// Config.MaxResponseBytes is zero (GATEWAY_MAX_RESPONSE_SIZE).
const DefaultMaxResponseBytes int64 = 50 << 20

func (c *Config) maxResponseBytes() int {
	if c == nil || c.MaxResponseBytes <= 0 {
		return int(DefaultMaxResponseBytes)
	}
	return int(min(c.MaxResponseBytes, math.MaxInt))
}

const (
	// maxKeptStart and maxKeptEnd bound what is kept of the start and of the
	// end of a stream that passed the limit. The end is kept in two parts of
	// up to maxKeptEnd (keptStream.before and end). An event is never cut, so
	// one that is larger is kept whole.
	maxKeptStart = 1 << 20
	maxKeptEnd   = 4 << 20
)

// keptStream is what the gateway keeps of a stream it relays: all of it up to
// limit, and past that the first and the last whole events. The start has the
// model and the prompt tokens (Anthropic's message_start), the end the usage
// and the end marker, so such a stream is still charged and its end is known.
// The client gets every byte either way.
type keptStream struct {
	limit   int
	dialect streamDialect
	framer  *eventFramer
	// collected: the stream is a bridge's, whose driver keeps all text and
	// tool call arguments.
	collected bool

	// beside is the size of what the gateway holds of the stream elsewhere,
	// for the response filters. It counts toward the limit.
	beside int

	past bool
	all  []byte // the whole stream, until it is past the limit
	// The rest is for a stream past the limit. Reading 50 MiB of events takes
	// seconds, so it begins at half the limit, a little with each read.
	framed int // how much of all has been read
	// end has the latest events and before the ones before them. Once end is
	// full it becomes before, whose events are dropped.
	start, before, end []byte
	startFull          bool
	// oversized: one event alone was over the limit and is dropped. inside: the
	// end of it is still to come.
	oversized, inside bool

	mu     sync.Mutex // guards joined: the analysis calls bytes too
	joined []byte

	// The size of the answer's text and of its tool call arguments, dropped
	// events included.
	text, args int
}

func newKeptStream(limit int, contentType string, dialect streamDialect, collected bool) *keptStream {
	return &keptStream{limit: limit, dialect: dialect, framer: newEventFramer(contentType), collected: collected}
}

func (k *keptStream) add(b []byte) {
	if k.past {
		k.frame(b)
		return
	}
	if len(k.all)+k.beside+len(b) <= k.limit {
		k.all = append(k.all, b...)
		if len(k.all) > k.limit/2 {
			k.catchUp(2 * len(b)) // done when the limit is reached
		}
		return
	}
	k.catchUp(len(k.all))
	k.past, k.all = true, nil
	k.frame(b)
}

// catchUp reads the next n bytes of all.
func (k *keptStream) catchUp(n int) {
	for to := min(k.framed+n, len(k.all)); k.framed < to; {
		next := min(k.framed+64<<10, to)
		k.frame(k.all[k.framed:next])
		k.framed = next
	}
}

// frame reads the next bytes of the stream.
func (k *keptStream) frame(b []byte) {
	k.joined = nil
	for _, ev := range k.framer.feed(b) {
		if k.inside { // what is left of the event that was dropped
			k.inside = false
			k.text += len(ev.raw)
			continue
		}
		k.text += len(k.dialect.text(ev))
		if k.collected {
			k.args += k.dialect.argsSize(ev)
		}
		if k.start == nil || !k.startFull && len(k.start)+len(ev.raw) <= min(maxKeptStart, k.limit/8) {
			k.start = append(k.start, ev.raw...)
			continue
		}
		k.startFull = true
		k.end = append(k.end, ev.raw...)
		if len(k.end) >= min(maxKeptEnd, k.limit/4) {
			k.before, k.end = k.end, nil
		}
	}
	if len(k.framer.buf) > k.limit {
		// Almost all of an event that large is what the model generated, so
		// its size stands for its text.
		k.text += k.framer.dropUnfinished()
		k.oversized, k.inside = true, true
		if k.start == nil && k.framer.wire == wireJSONArray {
			k.start = []byte("[")
		}
	}
}

// bytes is what is kept: the stream, or its start and end put together, which
// reads as a stream of the same format. It must not be changed.
func (k *keptStream) bytes() []byte {
	if !k.past {
		return k.all
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.joined == nil {
		rest := k.framer.buf
		if k.inside {
			rest = nil
		}
		k.joined = make([]byte, 0, len(k.start)+len(k.before)+len(k.end)+len(rest))
		for _, part := range [][]byte{k.start, k.before, k.end, rest} {
			k.joined = append(k.joined, part...)
		}
	}
	return k.joined
}

// ended is streamEnded for the kept stream. An event that was dropped may have
// been its end: when the upstream closed it cleanly, it ended.
func (k *keptStream) ended(cut cutStream) bool {
	return k.oversized || streamEnded(k.bytes(), cut)
}

// tooLargeToCollect reports a bridge's stream whose text and arguments are too
// large for its driver to keep.
func (k *keptStream) tooLargeToCollect() bool {
	return k.collected && (k.oversized || k.text+k.args > k.limit)
}

// argsSize is the size of the tool call arguments an event carries.
func (d streamDialect) argsSize(ev streamEvent) (n int) {
	ops, _ := d.callOps(ev)
	for _, op := range ops {
		n += len(op.args)
	}
	return n
}

// heldToScreen is the size of what the gateway holds of a stream to screen it:
// its text, the events held back and the event still arriving. Over the limit
// the response filters can't be given all of the answer.
func heldToScreen(text *streamText, hold *toolCallHold, framer *eventFramer) int {
	n := text.Len() + len(text.held) + len(framer.buf)
	if hold != nil {
		n += len(hold.queue)
	}
	return n
}

// decodeStream makes the body of a compressed stream plain, as it is read. The
// gateway does not pass on the caller's Accept-Encoding for a stream, so only a
// vendor that compresses unasked sends one, and the caller may not be able to
// read it. An encoding the gateway can't read is left as it is.
func decodeStream(resp *http.Response) {
	var open func(io.Reader) (io.Reader, error)
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "gzip":
		open = func(r io.Reader) (io.Reader, error) { return gzip.NewReader(r) }
	case "br", "brotli":
		open = func(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil }
	default:
		return
	}
	resp.Body = &decodedBody{ReadCloser: resp.Body, open: open}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.ContentLength = -1
}

// decodedBody opens its decoder on the first Read: gzip's waits for the body.
type decodedBody struct {
	io.ReadCloser
	open    func(io.Reader) (io.Reader, error)
	decoder io.Reader
}

func (b *decodedBody) Read(p []byte) (int, error) {
	if b.decoder == nil {
		d, err := b.open(b.ReadCloser)
		if err != nil {
			return 0, err
		}
		b.decoder = d
	}
	return b.decoder.Read(p)
}
