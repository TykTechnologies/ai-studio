package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/pkg/streamtools"
)

// DefaultMaxResponseBytes is the most the gateway keeps of one answer when
// Config.MaxResponseBytes is zero (GATEWAY_MAX_RESPONSE_SIZE).
const DefaultMaxResponseBytes int64 = streamtools.DefaultMaxBytes

func (c *Config) maxResponseBytes() int {
	if c == nil || c.MaxResponseBytes <= 0 {
		return int(DefaultMaxResponseBytes)
	}
	return int(min(c.MaxResponseBytes, math.MaxInt-1)) // limit+1 is read
}

const (
	// maxKeptStart and maxKeptEnd bound what is kept of the start and of the
	// end of a stream that passed the limit. The end is kept in two parts of
	// up to maxKeptEnd (keptStream.before and end). An event is never cut: a
	// larger one is kept whole, up to a quarter of the limit, and past that as
	// its summary.
	maxKeptStart = 1 << 20
	maxKeptEnd   = 4 << 20
	// Of an event too large to keep, this much of its start and of its end is
	// read (summary).
	droppedHead = 512
	droppedTail = 64 << 10
)

// keptStream is what the gateway keeps of a stream it relays: all of it up to
// limit, and past that the first and the last whole events. The start has the
// model and the prompt tokens (Anthropic's message_start), the end the usage
// and the end marker, so such a stream is still charged and its end is known.
// The client gets every byte either way.
//
// What the gateway holds to screen the stream (heldToScreen) has a limit of its
// own, on purpose. With one limit for both, an answer below it lost its body for
// the response plugins and its context ledger row, from about 60% of the limit
// when its events were large. So one stream takes up to about 2.5 times the
// limit: the copy, the text, and what growing buffers leave unused.
type keptStream struct {
	limit       int
	contentType string
	dialect     streamDialect
	framer      *eventFramer
	// collected: the stream is a bridge's, whose driver keeps all text and
	// tool call arguments.
	collected bool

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
	head, tail        []byte // of the event that was dropped last

	mu     sync.Mutex // guards joined: the analysis calls bytes too
	joined []byte

	// The size of the answer's text and of its tool call arguments, dropped
	// events included.
	text, args int
}

func newKeptStream(limit int, contentType string, dialect streamDialect, collected bool) *keptStream {
	return &keptStream{limit: limit, contentType: contentType, dialect: dialect, framer: newEventFramer(contentType), collected: collected}
}

func (k *keptStream) add(b []byte) {
	if k.past {
		k.frame(b)
		return
	}
	if len(k.all)+len(b) <= k.limit {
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
			k.keepSummary(k.head, k.withTail(ev.raw))
			continue
		}
		k.text += len(k.dialect.text(ev))
		if k.collected {
			k.args += k.dialect.argsSize(ev)
		}
		if len(ev.raw) > max(k.limit/4, droppedHead) {
			k.keepSummary(ev.raw[:droppedHead], ev.raw[len(ev.raw)-k.mostTail():])
			continue
		}
		k.keep(ev.raw)
	}
	if len(k.framer.buf) > k.limit {
		dropped := k.framer.dropUnfinished()
		if !k.inside {
			k.head, k.tail = bytes.Clone(dropped[:min(droppedHead, len(dropped))]), nil
		}
		k.tail = k.withTail(dropped)
		k.oversized, k.inside = true, true
	}
}

// keep adds a whole event to the start or the end.
func (k *keptStream) keep(raw []byte) {
	if string(k.start) == "[" && k.before == nil && len(k.end) == 0 {
		raw = bytes.TrimLeft(raw, ", \t\r\n") // the first element that is kept
	}
	if k.start == nil || !k.startFull && len(k.start)+len(raw) <= min(maxKeptStart, k.limit/8) {
		k.start = append(k.start, raw...)
		return
	}
	k.startFull = true
	k.end = append(k.end, raw...)
	if len(k.end) >= min(maxKeptEnd, k.limit/4) {
		k.before, k.end = k.end, nil
	}
}

// keepSummary keeps the summary of an event that is too large.
func (k *keptStream) keepSummary(head, tail []byte) {
	if k.start == nil && k.framer.wire == wireJSONArray {
		k.start = []byte("[")
	}
	k.keep(k.summary(head, tail))
}

func (k *keptStream) mostTail() int { return min(droppedTail, k.limit/4) }

// withTail is the tail with b after it.
func (k *keptStream) withTail(b []byte) []byte {
	b = b[max(0, len(b)-k.mostTail()):]
	return append(bytes.Clone(k.tail[max(0, len(k.tail)+len(b)-k.mostTail()):]), b...)
}

// summary is a short event that stands for one too large to keep: the usage and
// the end marker found at its end. It is nil when there is neither, and for an
// AWS event stream, whose usage comes in a small event of its own.
//
// Nothing else of an event over the limit is charged, on purpose. Its size says little
// about its tokens: it may be an image in base64, or a closing event that
// repeats the whole answer. When the vendor reports the usage nowhere else, the
// estimate counts the text of the other events only, so it is too low rather
// than many times too high.
func (k *keptStream) summary(head, tail []byte) []byte {
	if k.framer.wire == wireEventStream {
		return nil
	}
	data := k.dialect.summarize(head, tail)
	if data == nil {
		return nil
	}
	switch k.framer.wire {
	case wireSSE:
		return append(append([]byte("data: "), data...), "\n\n"...)
	case wireJSONArray:
		return append([]byte(",\n"), data...)
	}
	return append(data, '\n')
}

// summarize makes an event of what the start (head) and the end (tail) of a
// larger one say of the usage and of the stream's end, or returns nil.
func (d streamDialect) summarize(head, tail []byte) []byte {
	ev, usage := map[string]any{}, "usage"
	member := func(in map[string]any, key string, depth int) {
		if v := lastMember(tail, key, depth); saysSomething(v) {
			in[key] = v
		}
	}
	switch d {
	case "google_ai", "vertex":
		usage = "usageMetadata"
		candidate := map[string]any{}
		member(candidate, "finishReason", 3) // in an object in an array
		ev["candidates"] = []any{candidate}
		member(ev, "modelVersion", 1)
	case "ollama":
		usage = "eval_count"
		member(ev, "done", 1)
		member(ev, "prompt_eval_count", 1)
	default:
		// The type is the event's name, or its first member.
		kind, _ := parseSSEFields(head)
		if kind == "" {
			_ = json.Unmarshal(memberAt(head, bytes.Index(head, []byte(`"type"`)), "type"), &kind)
		}
		if kind != "" {
			ev["type"] = kind
		}
		if strings.HasPrefix(kind, "response.") {
			response := map[string]any{}
			member(response, "usage", 2)
			member(response, "service_tier", 2)
			ev["response"] = response
			break
		}
		choice := map[string]any{}
		member(choice, "finish_reason", 3)
		ev["choices"] = []any{choice}
		member(ev, "service_tier", 1)
	}
	member(ev, usage, 1)
	data, err := json.Marshal(ev)
	if err != nil || ev[usage] == nil && !d.ends(streamEvent{data: data}) {
		return nil
	}
	return data
}

// lastMember is the value of the last member called key in b, the end of a JSON
// object, that lies depth objects and arrays deep (1: a member of the object
// itself). The depth matters: an event may repeat the caller's tool schemas and
// metadata, or carry a tool call's arguments, with members of the same name.
func lastMember(b []byte, key string, depth int) json.RawMessage {
	b = bytes.TrimSpace(b)
	if !bytes.HasSuffix(b, []byte("}")) {
		return nil
	}
	// Backward from the end, which is known to be outside a string.
	at := 0
	for i := len(b) - 1; i >= 0; i-- {
		switch b[i] {
		case '}', ']':
			at++
		case '{', '[':
			at--
		case '"':
			end := i
			for i--; i >= 0 && (b[i] != '"' || escaped(b[:i])); i-- {
			}
			if i >= 0 && at == depth && string(b[i+1:end]) == key {
				if v := memberAt(b, i, key); v != nil {
					return v
				}
			}
		}
	}
	return nil
}

// escaped reports that the byte after b, in a JSON string, is escaped.
func escaped(b []byte) bool {
	return (len(b)-len(bytes.TrimRight(b, "\\")))%2 == 1
}

// memberAt is the value of the member whose name, key, is at b[at:].
func memberAt(b []byte, at int, key string) (v json.RawMessage) {
	if at < 0 {
		return nil
	}
	rest, isName := bytes.CutPrefix(bytes.TrimLeft(b[at+len(key)+2:], " \t\r\n"), []byte(":"))
	if !isName || json.NewDecoder(bytes.NewReader(rest)).Decode(&v) != nil {
		return nil
	}
	return v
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
			// Where the event ends is not known, so neither is how deep a
			// member lies: a tool call's arguments could pass for the usage.
			rest = nil
		}
		k.joined = make([]byte, 0, len(k.start)+len(k.before)+len(k.end)+len(rest))
		for _, part := range [][]byte{k.start, k.before, k.end, rest} {
			k.joined = append(k.joined, part...)
		}
	}
	return k.joined
}

// ended is streamEnded for the kept stream.
func (k *keptStream) ended(cut cutStream) bool {
	return streamEnded(k.bytes(), cut)
}

// tooLargeToCollect reports a bridge's stream whose text and arguments are too
// large for its driver to keep.
func (k *keptStream) tooLargeToCollect() bool {
	return k.collected && (k.oversized || k.text+k.args > k.limit)
}

// argsSize is the size of the tool calls an event carries: ids, names, arguments.
// No bridge uses the Responses API. One that does must also count a call that
// comes in its closing item only.
func (d streamDialect) argsSize(ev streamEvent) (n int) {
	ops, _ := d.callOps(ev)
	for _, op := range ops {
		if d == "openai_responses" && (op.key.reading > 0 || op.whole) {
			continue // the same call again: another reading of it, or the item that closes it
		}
		n += len(op.id) + len(op.name) + len(op.args)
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
	open := bodyDecoders[strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))]
	if open == nil {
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
