package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/switches"
)

// maxExpansion bounds how much of a compressed answer over the limit is decoded
// to find its usage, as a multiple of the limit.
const maxExpansion = 20

// errAnswerTooLarge: a compressed answer is larger than the limit once decoded.
var errAnswerTooLarge = errors.New("the decoded answer is larger than the gateway can hold")

// answerBuffer holds a buffered answer as the vendor sent it, up to limit.
// Past it the answer is dropped and large has what is needed to charge it.
type answerBuffer struct {
	buffer *bytes.Buffer
	limit  int
	large  *largeAnswer
	// decoded is what plain made of buffer, read as encoding.
	decoded  []byte
	encoding string
}

func newAnswerBuffer() answerBuffer {
	return answerBuffer{buffer: &bytes.Buffer{}, limit: int(DefaultMaxResponseBytes)}
}

func (a *answerBuffer) add(b []byte, contentEncoding string) {
	if a.large == nil && a.buffer.Len()+len(b) <= a.limit {
		a.buffer.Write(b)
		return
	}
	a.drop(contentEncoding)
	_, _ = a.large.Write(b)
}

// drop makes the answer a large one.
func (a *answerBuffer) drop(contentEncoding string) {
	if a.large == nil {
		a.large = newLargeAnswer(contentEncoding, a.limit)
		_, _ = a.large.Write(a.buffer.Bytes())
		a.replace(nil)
	}
}

// replace puts body in the place of the answer.
func (a *answerBuffer) replace(body []byte) {
	a.buffer, a.decoded = bytes.NewBuffer(body), nil
}

// plain is the whole answer, decoded, which is done once. One that is over the
// limit only then is dropped too, and large set.
func (a *answerBuffer) plain(contentEncoding string) ([]byte, error) {
	if a.decoded != nil && a.encoding == contentEncoding {
		return a.decoded, nil
	}
	body, rest, err := decodeUpTo(a.buffer.Bytes(), contentEncoding, a.limit)
	if rest == nil {
		a.decoded, a.encoding = body, contentEncoding // nil after an error
		return body, err
	}
	a.large = newLargeAnswer("", a.limit)
	_, _ = a.large.Write(body)
	if err := a.large.readFrom(a.large, rest, maxExpansion-1); err != nil {
		a.large.cut = true
		logger.Debugf("a compressed answer was not decoded to its end: %v", err)
	}
	a.replace(nil)
	return nil, errAnswerTooLarge
}

// captured is plain, or the answer as it came when it can't be decoded.
func (a *answerBuffer) captured(contentEncoding string) []byte {
	body, err := a.plain(contentEncoding)
	if errors.Is(err, errAnswerTooLarge) {
		return nil // large has it
	}
	if err != nil {
		logger.Errorf("the captured answer could not be decoded: %v", err)
		return a.buffer.Bytes()
	}
	return body
}

// close ends the reading of a large answer. The call may be made twice.
func (a *answerBuffer) close() {
	if a.large != nil {
		a.large.close()
	}
}

// largeAnswer reads an answer that is not kept, for its charge and its log
// entry: its start, and its end, where vendors put the usage.
type largeAnswer struct {
	size       int // decoded
	start, end []byte
	// cut: the answer was not read to its end, so end is not the end of it.
	cut  bool
	text textCounter

	limit int
	pipe  *io.PipeWriter // to the decoder, nil when there is none
	done  chan struct{}
}

func newLargeAnswer(contentEncoding string, limit int) *largeAnswer {
	l := &largeAnswer{limit: limit}
	open := bodyDecoders[strings.ToLower(contentEncoding)]
	if open == nil { // plain, or an encoding nobody here can read
		return l
	}
	pr, pw := io.Pipe()
	l.pipe, l.done = pw, make(chan struct{})
	safe.Go("large-answer-decoder", func() {
		defer close(l.done)
		defer pr.Close() // the writes fail from then on, and are not needed
		plain, err := open(pr)
		if err == nil {
			err = l.readFrom(plainWriter{l}, plain, maxExpansion)
		}
		if err != nil {
			l.cut = true
			// Also when the client left, which is no fault.
			logger.Debugf("a compressed answer was not decoded to its end: %v", err)
		}
	})
	return l
}

// readFrom copies body to w, up to times the limit.
func (l *largeAnswer) readFrom(w io.Writer, body io.Reader, times int) error {
	most := &io.LimitedReader{R: body, N: int64(l.limit) * int64(times)}
	_, err := io.Copy(w, most)
	l.cut = most.N <= 0
	return err
}

// Write takes the answer as the vendor sent it. It never fails.
func (l *largeAnswer) Write(b []byte) (int, error) {
	if l.pipe != nil {
		_, _ = l.pipe.Write(b)
	} else {
		l.read(b)
	}
	return len(b), nil
}

type plainWriter struct{ l *largeAnswer }

func (w plainWriter) Write(b []byte) (int, error) { w.l.read(b); return len(b), nil }

func (l *largeAnswer) read(b []byte) {
	l.size += len(b)
	l.text.read(b)
	if n := maxBodySize - len(l.start); n > 0 {
		l.start = append(l.start, b[:min(n, len(b))]...)
	}
	l.end = append(l.end, b[max(0, len(b)-droppedTail):]...)
	if len(l.end) > 2*droppedTail {
		l.end = l.end[:copy(l.end, l.end[len(l.end)-droppedTail:])]
	}
}

// close waits for the decoder. The answer can be read after it.
func (l *largeAnswer) close() {
	if l.pipe != nil {
		_ = l.pipe.Close()
		<-l.done
	}
}

// isObject: what was read is one whole JSON object.
func (l *largeAnswer) isObject() bool {
	return l.text.closed && bytes.HasPrefix(bytes.TrimSpace(l.start), []byte("{"))
}

// logged is the answer as the proxy log shows it (loggedText).
func (l *largeAnswer) logged() string {
	text := l.start
	for n := 0; n < utf8.UTFMax && len(text) > 0 && !utf8.Valid(text); n++ {
		text = text[:len(text)-1] // a character cut in two
	}
	if utf8.Valid(text) && bytes.IndexByte(text, 0) < 0 {
		return string(text)
	}
	return fmt.Sprintf("not text: %s, %d bytes", http.DetectContentType(l.start), l.size)
}

// charged is a JSON object of the top-level members a vendor's parser reads for
// the charge, found at the start or the end of the answer, and whether a usage
// is among them, which the parser may still not be able to read. It is nil when
// there are none. "background" is one of them: the native reconciler charges such
// a response.
func (l *largeAnswer) charged() (body []byte, usage bool) {
	found := map[string]json.RawMessage{}
	first := startMembers(l.start)
	for _, key := range []string{"background", "model", "modelVersion", "service_tier", "usage", "usageMetadata", "done", "prompt_eval_count", "eval_count"} {
		if v := first[key]; v != nil {
			found[key] = v
		} else if l.cut {
			continue // how deep a member of end lies is not known
		} else if v := lastMember(l.end, key, 1); v != nil {
			found[key] = v
		}
	}
	if len(found) == 0 {
		return nil, false
	}
	body, _ = json.Marshal(found) // of members that were just decoded
	return body, saysSomething(found["usage"]) || saysSomething(found["usageMetadata"]) || found["eval_count"] != nil
}

// startMembers are the members of the JSON object b is the start of, up to the
// one that is cut off.
func startMembers(b []byte) map[string]json.RawMessage {
	members := map[string]json.RawMessage{}
	d := json.NewDecoder(bytes.NewReader(b))
	if open, _ := d.Token(); open != json.Delim('{') {
		return nil
	}
	for {
		key, _ := d.Token()
		name, ok := key.(string)
		var v json.RawMessage
		if !ok || d.Decode(&v) != nil {
			return members
		}
		members[name] = v
	}
}

// analyzeLargeAnswer records an answer over the limit, which the vendor bills
// like any other: logCode is what the client got. When no usage can be read in an
// answer that was refused or not read to its end, it is estimated, as for a
// stream, with reason: the prompt, and the text read unless it was refused. A
// vendor's error is not billed.
func (p *Proxy) analyzeLargeAnswer(llm *models.LLM, app *models.App, large *largeAnswer, vendorCode, logCode int, reason streamCut, reqBody []byte, r *http.Request) {
	body, usage := large.charged()
	// Hugging Face's parser reads no usage: it counts the whole answer.
	counted := llm.Vendor == models.HUGGINGFACE
	if usage && !counted {
		_, _, response, err := switches.AnalyzeResponse(llm, app, vendorCode, body, r)
		// No response and no error: the parser leaves it uncharged on purpose.
		usage = err == nil && (response == nil || reportsUsage(response))
	}
	if (counted || !usage && (large.cut || logCode != vendorCode)) && billedByTokens(vendorCode, r) {
		cut := cutStream{reason: reason, upstreamStatus: vendorCode, dialect: streamDialect(requestFilterFormatFor(r, llm))}
		if counted { // refused or not, as a usage would be charged
			cut.past, cut.text = true, large.size
		} else if reason != cutTooLarge || logCode == vendorCode {
			cut.past, cut.text = true, large.text.n
		}
		p.analyzeCutStream(llm, app, r, cut, logCode, []byte(large.logged()), nil, reqBody, nil)
		return
	}
	analyzeAnswer(p.gatewayService, llm, app, vendorCode, logCode, body, large.logged(), reqBody, withoutLedger(r))
}

func billedByTokens(vendorCode int, r *http.Request) bool {
	return vendorCode >= 200 && vendorCode < 300 && !billedWithoutTokens(r.URL.Path)
}

// analyzePassedOn records an answer that was passed on. whole: it had arrived to
// its end, whether or not the client took it. Else reason is why it had not, and
// logCode what the log shows.
func (p *Proxy) analyzePassedOn(llm *models.LLM, app *models.App, c *responseCapture, whole bool, logCode int, reason streamCut, reqBody []byte, r *http.Request) {
	answer, encoding, vendorCode := c.answerBuffer, c.header.Get("Content-Encoding"), c.statusCode
	p.goAnalyzeFor(r, func() {
		if whole {
			if body := answer.captured(encoding); answer.large == nil {
				p.analyzeResponse(llm, app, vendorCode, body, reqBody, r)
				return
			}
		} else if contentType := c.header.Get("Content-Type"); answer.large == nil && encoding == "" && !isJSON(contentType) && llm.Vendor != models.HUGGINGFACE && billedByTokens(vendorCode, r) {
			// The vendor streamed on this route. No reader knows Hugging Face's
			// streams: they are counted whole, as an answer over the limit is.
			cut := cutStream{reason: reason, upstreamStatus: vendorCode, contentType: contentType, dialect: streamDialect(requestFilterFormatFor(r, llm))}
			p.analyzeCutStream(llm, app, r, cut, logCode, nil, answer.buffer.Bytes(), reqBody, nil)
			return
		} else {
			answer.drop(encoding)
		}
		answer.close()
		// The vendor's end of the body can come after that of its JSON object,
		// and is not read once the client has left.
		whole = whole || isJSON(c.header.Get("Content-Type")) && answer.large.isObject()
		answer.large.cut = answer.large.cut || !whole
		p.analyzeLargeAnswer(llm, app, answer.large, vendorCode, logCode, reason, reqBody, r)
	})
}

// refuseLargeAnswer refuses an answer over the limit that a response plugin or
// filter has to read whole. It is no vendor failure, and does not fail over:
// the next vendor would bill the same answer again.
func (p *Proxy) refuseLargeAnswer(w http.ResponseWriter, r *http.Request, llm *models.LLM, app *models.App, large *largeAnswer, vendorCode int, reqBody []byte) (status int) {
	status = streamTooLarge.logStatus()
	noteStreamEnd(r, string(llm.Vendor), streamTooLarge)
	tellOuterHop(r, streamTooLarge)
	p.goAnalyzeFor(r, func() {
		p.analyzeLargeAnswer(llm, app, large, vendorCode, status, cutTooLarge, reqBody, r)
	})
	e := responseTooLarge()
	logger.Log.Warn().Ctx(r.Context()).Int("bytes", large.size).Msg(e.Message)
	writeErrorResponse(w, ErrorResponse{Status: status, Message: e.Message, Error: codeResponseTooLarge}, false)
	return status
}
