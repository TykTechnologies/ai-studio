package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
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

// maxLogOnlyHeld bounds the copies that wait for log-only filters, of all
// requests together; a variable so tests can lower it.
var maxLogOnlyHeld int64 = 256 << 20

var logOnlyHeld atomic.Int64

// maxLogOnlyChecks is how many of these checks run at once in the process, so
// a slow filter can't pile them up behind small answers. An answer over it is
// recorded as not checked; none waits for its turn. A variable so tests can
// lower it.
var maxLogOnlyChecks int64 = 64

var logOnlyChecks atomic.Int64

// logOnlyDecoding lets one copy at a time be decoded, so that no more than one
// is held before it is counted.
var logOnlyDecoding sync.Mutex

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
	p.goCheckLogOnly(llm, len(a.body)+len(a.request), r, func(r *http.Request) (why string) {
		if a.encoding != "" {
			// One that can't be decoded is given as it came, and is unreadable.
			body, held, rest, err := decodeHeld(a.body, a.encoding, p.config.maxResponseBytes())
			defer logOnlyHeld.Add(-int64(len(body)))
			switch {
			case rest != nil:
				return tooLargeToCheck
			case held > maxLogOnlyHeld:
				return tooManyToCheck
			case err == nil:
				a.body = body
			}
		}
		if a.stream && !isPlainJSON(a.contentType, a.body) {
			return p.checkLogOnlyStream(llm, a, r)
		}
		_, _, _ = ExecuteBufferedResponseFilters(llm, p.gatewayService,
			BufferedResponse{Body: a.body, Format: string(a.dialect), RequestBody: a.request}, a.status, r)
		return ""
	})
}

// decodeHeld is decodeUpTo that adds the decoded size to logOnlyHeld, and
// returns the new total. The caller takes it off again.
func decodeHeld(data []byte, encoding string, limit int) (body []byte, held int64, rest io.Reader, err error) {
	logOnlyDecoding.Lock()
	defer logOnlyDecoding.Unlock()
	body, rest, err = decodeUpTo(data, encoding, limit)
	return body, logOnlyHeld.Add(int64(len(body))), rest, err
}

// goCheckLogOnly runs check in the background, within the time the last check
// of a stream has, while size bytes are held for it. A why it returns says
// that not all was checked.
func (p *Proxy) goCheckLogOnly(llm *models.LLM, size int, r *http.Request, check func(r *http.Request) (why string)) {
	release := func() {
		logOnlyHeld.Add(-int64(size))
		logOnlyChecks.Add(-1)
	}
	held, checks := logOnlyHeld.Add(int64(size)), logOnlyChecks.Add(1)
	if held > maxLogOnlyHeld || checks > maxLogOnlyChecks {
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
		why := ""
		if safe.CallRedacted("log-only response filters", func() { why = check(limited) }) {
			why = "the check failed"
		}
		if why != "" {
			recordUnscreened(r, llm, llm.Filters, "proxy_response", why, why == tooLargeToCheck)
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
	var kept growingCopy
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

// growingCopy counts what is kept only for log-only filters in logOnlyHeld
// while it grows. It is for one goroutine.
type growingCopy struct {
	held   int64
	noRoom bool // for all of it
}

// add reports whether there is room for n more bytes, and counts them.
func (c *growingCopy) add(n int) bool {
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

// release ends the count, as the check that follows counts for itself.
func (c *growingCopy) release() {
	logOnlyHeld.Add(-c.held)
	c.held = 0
}

// teedBody is an answer's body that keeps a copy of what is read, while there
// is room.
type teedBody struct {
	io.ReadCloser
	copied *keptStream
	growingCopy
}

func (b *teedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.copied != nil && !b.copied.past {
		if b.add(n) {
			b.copied.add(p[:n])
		} else {
			b.copied = nil
		}
		if b.copied == nil || b.copied.past { // nothing is left to check
			b.release()
		}
	}
	return n, err
}

// resultLines are the messages of a results download, up to limit bytes, for
// the log-only response filters.
type resultLines struct {
	limit, size int
	messages    [][]byte
	unread      int // lines the gateway could not read
	growingCopy
}

func (l *resultLines) add(message []byte, err error) {
	switch {
	case l == nil:
	case err != nil:
		l.unread++
	case message != nil && l.size <= l.limit && !l.noRoom:
		if l.size += len(message); l.size <= l.limit && l.growingCopy.add(len(message)) {
			l.messages = append(l.messages, bytes.Clone(message))
		}
	}
}

// checkLogOnlyResults is checkLogOnly for the lines of a results download.
func (p *Proxy) checkLogOnlyResults(llm *models.LLM, l *resultLines, r *http.Request) {
	held := int(l.held)
	l.release()
	if l.unread > 0 {
		recordUnscreened(r, llm, llm.Filters, "proxy_response", fmt.Sprintf("%d results could not be read", l.unread), true)
	}
	if len(l.messages) == 0 && l.size == 0 {
		return
	}
	p.goCheckLogOnly(llm, held, r, func(r *http.Request) string {
		for i, m := range l.messages {
			if r.Context().Err() != nil {
				return fmt.Sprintf("ran out of time after %d of %d results", i, len(l.messages))
			}
			_, _, _ = ExecuteBufferedResponseFilters(llm, p.gatewayService,
				BufferedResponse{Body: m, Format: string(llm.Vendor)}, http.StatusOK, r)
		}
		if l.size > l.limit || l.noRoom {
			return fmt.Sprintf("the results after the first %d are more than the gateway can hold", len(l.messages))
		}
		return ""
	})
}
