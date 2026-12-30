package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/scripting"
)

// Response filters in log-only mode (models.FilterModeLogOnly) never stand
// between the vendor and the client: the answer goes out as if they were not
// attached, and they then read a copy of it. A copy over the gateway's
// response size limit, one there is no room for, or one that comes while too
// many are being checked is recorded as not checked. Request and tool filters
// in log-only mode run in the chain, where scripting.NewFilterRunner makes
// them change nothing.

// maxLogOnlyHeld bounds what is kept for log-only filters, of all requests
// together: the answers that wait for them, the copies made for them, and what
// a check reads out of an answer. Whatever is kept is counted (heldCount), and
// what is no longer counted is dropped. A variable so tests can lower it.
var maxLogOnlyHeld int64 = 256 << 20

var logOnlyHeld atomic.Int64

// maxLogOnlyChecks is how many of these checks run at once in the process, so
// a slow filter can't pile them up behind small answers. An answer over it is
// recorded as not checked; none waits for its turn. A variable so tests can
// lower it.
var maxLogOnlyChecks int64 = 64

var logOnlyChecks atomic.Int64

// splitResponseFilters returns llm without its log-only response filters, and
// llm with only those. With none, it returns llm itself and nil.
func splitResponseFilters(llm *models.LLM) (enforced, logOnly *models.LLM) {
	isLogOnly := func(f *models.Filter) bool { return f.ResponseFilter && f.LogOnly() }
	if !slices.ContainsFunc(llm.Filters, isLogOnly) {
		return llm, nil
	}
	rest, only := *llm, *llm
	rest.Filters, only.Filters = nil, nil
	for _, f := range llm.Filters {
		if isLogOnly(f) {
			only.Filters = append(only.Filters, f)
		} else {
			rest.Filters = append(rest.Filters, f)
		}
	}
	return &rest, &only
}

// recordUnscreened records for each log-only filter of filters that it was not
// given the traffic; refused as in scripting.Unscreened.
func recordUnscreened(r *http.Request, llm *models.LLM, filters []*models.Filter, scope, why string, refused bool) {
	ctx := context.WithoutCancel(r.Context())
	for _, f := range filters {
		if f.LogOnly() {
			scripting.RecordComplianceEvents(ctx, scripting.Unscreened(f, why, refused, filterRequestID(r)),
				f.Name, scope, contextAppID(r), 0, llm.ID, string(llm.Vendor), "")
		}
	}
}

// answerCopy is an answer the client has, for the log-only response filters.
type answerCopy struct {
	status      int
	body        []byte
	contentType string
	encoding    string // of body, "" when it is plain
	stream      bool
	dialect     streamDialect
	request     []byte
	// tooLarge: the answer is over the limit, and body is not all of it.
	tooLarge bool
	// noRoom: the copy was given up, as maxLogOnlyHeld was reached.
	noRoom bool
	// made is the copy body is of, when it was made for these filters and so is
	// counted already. Otherwise body is what the gateway keeps for itself too.
	made *heldCopy
}

const (
	tooLargeToCheck = "the answer is larger than the gateway can hold"
	tooManyToCheck  = "too many answers wait to be checked"
)

// checkLogOnly runs the filters of llm (splitResponseFilters) on a, in the
// background. llm may be nil. Nothing it finds changes the call.
func (p *Proxy) checkLogOnly(llm *models.LLM, a answerCopy, r *http.Request) {
	if llm == nil {
		return
	}
	if bedrockInvokeStream(r.URL.Path) {
		recordUnscreened(r, llm, llm.Filters, "proxy_response", "the gateway cannot screen Bedrock's invoke-with-response-stream", true)
		return
	}
	if a.tooLarge {
		recordUnscreened(r, llm, llm.Filters, "proxy_response", tooLargeToCheck, true)
		return
	}
	if a.noRoom {
		recordUnscreened(r, llm, llm.Filters, "proxy_response", tooManyToCheck, false)
		return
	}
	size, drop := len(a.request), func() {}
	if a.made != nil {
		drop = a.made.drop
	} else {
		size += len(a.body)
	}
	p.goCheckLogOnly(llm, size, r, drop, func(r *http.Request) (why string, refused bool) {
		if a.encoding != "" && !strings.EqualFold(a.encoding, "identity") {
			plain, err := decodeHeld(a.body, a.encoding, p.config.maxResponseBytes())
			defer plain.drop()
			switch {
			case plain.tooLarge:
				return tooLargeToCheck, true
			case plain.noRoom:
				return tooManyToCheck, false
			case err == nil:
				a.body = plain.data
			}
			// One that can't be decoded is given as it came, and is unreadable.
		}
		if a.stream && !isPlainJSON(a.contentType, a.body) {
			return p.checkLogOnlyStream(llm, a, r), false
		}
		var text heldCount // read from the body
		defer text.release()
		if !text.add(len(a.body)) {
			return tooManyToCheck, false
		}
		_, _, _ = ExecuteBufferedResponseFilters(llm, p.gatewayService,
			BufferedResponse{Body: a.body, Format: string(a.dialect), RequestBody: a.request}, a.status, r)
		return "", false
	})
}

// checkLogOnlyKept is checkLogOnly for a stream the gateway relayed and kept
// for itself. a has the rest of the answer. The kept bytes are put together
// only if they are read: for one past the limit that takes a copy.
func (p *Proxy) checkLogOnlyKept(llm *models.LLM, kept *keptStream, a answerCopy, r *http.Request) {
	if llm == nil {
		return
	}
	if a.tooLarge = kept.past; !a.tooLarge {
		a.body = kept.bytes()
	}
	p.checkLogOnly(llm, a, r)
}

// decodeHeld decodes an answer into a copy of its own, up to limit. The copy is
// never nil; with an error it is empty.
func decodeHeld(data []byte, encoding string, limit int) (*heldCopy, error) {
	plain := &heldCopy{limit: limit}
	open := bodyDecoders[strings.ToLower(encoding)]
	if open == nil {
		return plain, fmt.Errorf("decompression is not supported for %s", encoding)
	}
	reader, err := open(bytes.NewReader(data))
	if err != nil {
		return plain, err
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := reader.Read(buf)
		if n > 0 && !plain.add(buf[:n]) || err == io.EOF {
			return plain, nil
		}
		if err != nil {
			plain.drop()
			return plain, err
		}
	}
}

// goCheckLogOnly runs check in the background, within the time the last check
// of a stream has, while size bytes are held for it. drop gives up what the
// caller has counted already, once check has ended or is not to run. A why
// check returns says that not all was checked; refused as in
// scripting.Unscreened.
func (p *Proxy) goCheckLogOnly(llm *models.LLM, size int, r *http.Request, drop func(), check func(r *http.Request) (why string, refused bool)) {
	var held heldCount
	release := func() {
		drop()
		held.release()
		logOnlyChecks.Add(-1)
	}
	checks := logOnlyChecks.Add(1)
	if !held.add(size) || checks > maxLogOnlyChecks {
		release()
		recordUnscreened(r, llm, llm.Filters, "proxy_response", tooManyToCheck, false)
		return
	}
	// The request's timing is complete without this.
	r = r.WithContext(withStreamTiming(r.Context(), nil))
	p.goAnalyzeFor(r, func() {
		defer release()
		limited, cancel := withLastCheckLimit(r)
		defer cancel()
		why, refused := "", false
		if safe.CallRedacted("log-only response filters", func() { why, refused = check(limited) }) {
			why = "the check failed"
		}
		if why != "" {
			recordUnscreened(r, llm, llm.Filters, "proxy_response", why, refused)
		}
	})
}

// checkLogOnlyStream runs the filters over a stream's copy as
// handleStreamingLLMRequest runs enforcing ones over the stream. All that
// arrived counts as sent.
func (p *Proxy) checkLogOnlyStream(llm *models.LLM, a answerCopy, r *http.Request) (why string) {
	r = withStreamChecks(r)
	r = r.WithContext(scripting.WithLogOnlyStream(r.Context(), &scripting.LogOnlyStream{}))
	framer := newEventFramer(a.contentType)
	text := newStreamText(a.dialect)
	var hold *toolCallHold
	if responseFiltersScanToolCalls(llm) {
		hold = newToolCallHold(a.dialect)
		hold.chat.Limit = p.config.maxResponseBytes()
	}
	// What is kept of the bytes read: the text or a call's arguments, and with
	// hold also the events held.
	var kept heldCount
	defer kept.release()
	perByte := 1
	if hold != nil {
		perByte = 2
	}
	classify := func() {
		_, calls, overflow := hold.take()
		_, _, _ = classifyHeldCalls(llm, p.gatewayService, calls, overflow, a.request, string(a.dialect), a.status, r)
	}
	observe := func(ev streamEvent) (delta string) {
		delta = text.observe(ev)
		if hold != nil {
			if _, ready := hold.observe(ev); ready {
				classify()
			}
		}
		text.pass(hold)
		text.sent = text.passed
		return delta
	}
	index := 0
	for piece := range slices.Chunk(a.body, streamReadSize) {
		if r.Context().Err() != nil {
			return fmt.Sprintf("ran out of time after %d of %d bytes", index*streamReadSize, len(a.body))
		}
		if !kept.add(perByte * len(piece)) {
			return tooManyToCheck
		}
		var delta strings.Builder
		events := framer.feed(piece)
		for _, ev := range events {
			delta.WriteString(observe(ev))
		}
		if len(events) > 0 {
			_, _, _ = ExecuteStreamTextFilters(llm, p.gatewayService, delta.String(), text.unreadableNow(), a.status, index, text.String(), r)
		}
		index++
	}
	if ev := framer.flush(); ev != nil {
		observe(*ev)
	}
	if !streamEnded(a.body, cutStream{upstreamStatus: a.status, contentType: a.contentType, dialect: a.dialect}) {
		_, _, _ = ExecuteLeftResponseFilters(llm, p.gatewayService, a.status, index, text, r)
		return ""
	}
	if hold != nil && hold.holding {
		classify()
	}
	_, _, _ = ExecuteFinalResponseFilters(llm, p.gatewayService, a.status, index, text.String(), text.unreadableAtEnd(), r)
	return ""
}

// heldCount counts bytes kept for log-only filters in logOnlyHeld. Whoever
// releases them drops the bytes too. It is for one goroutine at a time.
type heldCount struct {
	held   int64
	noRoom bool // for all of it
}

// add reports whether there is room for n more bytes, and counts them.
func (c *heldCount) add(n int) bool {
	if c.noRoom {
		return false
	}
	if logOnlyHeld.Add(int64(n)) > maxLogOnlyHeld {
		logOnlyHeld.Add(-int64(n))
		c.noRoom = true
		return false
	}
	c.held += int64(n)
	return true
}

func (c *heldCount) release() {
	logOnlyHeld.Add(-c.held)
	c.held = 0
}

// heldCopy is a copy of up to limit bytes that is made only for log-only
// filters, and counted while it grows. One that is too large, or for which
// there is no room, is dropped at once, as part of an answer is not checked.
type heldCopy struct {
	heldCount
	limit    int
	data     []byte
	tooLarge bool
}

// add appends b, and reports whether the copy is still all of what was added.
func (c *heldCopy) add(b []byte) bool {
	if c.tooLarge || c.noRoom {
		return false
	}
	need := len(c.data) + len(b)
	if need > c.limit {
		c.tooLarge = true
		c.drop()
		return false
	}
	if have := cap(c.data); need > have {
		size := max(need, min(2*have, c.limit))
		if !c.heldCount.add(size) {
			c.drop()
			return false
		}
		c.data = append(make([]byte, 0, size), c.data...)
		logOnlyHeld.Add(-int64(have))
		c.held -= int64(have)
	}
	c.data = append(c.data, b...)
	return true
}

// drop gives up the bytes and their count.
func (c *heldCopy) drop() {
	c.data = nil
	c.release()
}

// teedBody is an answer's body that copies what is read.
type teedBody struct {
	io.ReadCloser
	copied *heldCopy
}

func (b *teedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.copied.add(p[:n])
	}
	return n, err
}

// sliceSize is what a message takes in resultLines besides its bytes, which
// counts when a download has millions of short lines.
const sliceSize = 24

// resultLines are the messages of a results download, up to limit bytes, for
// the log-only response filters. The messages before the limit, or before there
// was no room, are kept and checked.
type resultLines struct {
	heldCount
	limit, size int
	messages    [][]byte
	unread      int // lines the gateway could not read
}

func (l *resultLines) add(message []byte, err error) {
	switch {
	case l == nil:
	case err != nil:
		l.unread++
	case message != nil && l.size <= l.limit && !l.noRoom:
		if l.size += len(message); l.size <= l.limit && l.heldCount.add(len(message)+sliceSize) {
			l.messages = append(l.messages, bytes.Clone(message))
		}
	}
}

// drop gives up the messages and their count.
func (l *resultLines) drop() {
	l.messages = nil
	l.release()
}

// checkLogOnlyResults is checkLogOnly for the lines of a results download.
func (p *Proxy) checkLogOnlyResults(llm *models.LLM, l *resultLines, r *http.Request) {
	if l.unread > 0 {
		recordUnscreened(r, llm, llm.Filters, "proxy_response", fmt.Sprintf("%d results could not be read", l.unread), true)
	}
	if len(l.messages) == 0 && l.size == 0 {
		return
	}
	p.goCheckLogOnly(llm, 0, r, l.drop, func(r *http.Request) (string, bool) {
		for i, m := range l.messages {
			if r.Context().Err() != nil {
				return fmt.Sprintf("ran out of time after %d of %d results", i, len(l.messages)), false
			}
			_, _, _ = ExecuteBufferedResponseFilters(llm, p.gatewayService,
				BufferedResponse{Body: m, Format: string(llm.Vendor)}, http.StatusOK, r)
		}
		if l.size > l.limit || l.noRoom {
			return fmt.Sprintf("the results after the first %d are more than the gateway can hold", len(l.messages)), false
		}
		return "", false
	})
}
