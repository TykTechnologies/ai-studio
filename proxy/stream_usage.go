package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	_ "github.com/TykTechnologies/midsommar/v2/pkg/tiktokenbpe" // SHA-1-free rank-file cache in FIPS mode
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/pkoukk/tiktoken-go"
)

// C-M10: a stream the gateway stops reading before its end (a response
// filter blocked it, the upstream broke off, the caller hung up) has been
// billed by the vendor for what it generated, but its usage event, which
// vendors send last, never arrived. Such a stream is charged from the raw
// chunks that did arrive: the whole events are read by the vendor's own
// parser, and when they carry no usage the tokens are estimated, the prompt
// from the request and the completion from the text streamed so far. The
// upstream is never drained to wait for the usage event.

// streamCut is why the gateway stopped reading a stream before its end
// (the reason label of aistudio_llm_estimated_usage_total).
type streamCut string

const (
	cutBlocked       streamCut = "blocked"
	cutUpstreamError streamCut = "upstream_error"
	cutClientGone    streamCut = "client_gone"
	cutTimeout       streamCut = "timeout"
	cutTooLarge      streamCut = "too_large"
	// noUsage is not a cut: the stream ended, but its vendor reported no
	// usage (an OpenAI stream without stream_options.include_usage). The
	// caller decides whether a stream carries usage, so such a stream is
	// charged from an estimate, never at nothing.
	noUsage streamCut = "no_usage"
)

// cutStream describes a stream cut short: the upstream's status,
// Content-Type and Content-Encoding (for the vendor's parser and the
// framer), and its dialect (for the text streamed so far).
type cutStream struct {
	reason          streamCut
	upstreamStatus  int
	contentType     string
	contentEncoding string
	dialect         streamDialect
	// past: the stream was over the limit, and raw is its start and end only
	// (keptStream). text is then the size of the whole stream's text.
	past bool
	text int
	// logCode and logBody, when set, are what a response plugin made of the
	// stream, which the proxy log then shows (analyzeEndedStream).
	logCode int
	logBody []byte
}

// because is cut with its reason.
func (c cutStream) because(reason streamCut) cutStream {
	c.reason = reason
	return c
}

// estimate is withEstimatedUsage from text, the text of the raw stream. Where
// raw is not all of the stream, the completion is scaled up to the whole text.
func (c cutStream) estimate(response models.ITokenResponse, reqBody []byte, text string, prompt, completion bool) (models.ITokenResponse, bool) {
	counted := response != nil && response.GetResponseTokens() > 0
	if c.past && text == "" && c.text > 0 {
		text = "text" // one token for its size, scaled up below
	}
	response, estimated := withEstimatedUsage(response, reqBody, text, prompt, completion)
	if g, ok := response.(*responses.GenericResponse); ok && estimated && !counted && c.past && c.text > len(text) && text != "" {
		g.CompletionTokens = int(float64(g.CompletionTokens) * float64(c.text) / float64(len(text)))
	}
	return response, estimated
}

// analyzeCutStream records a stream cut short. raw is what arrived from the
// upstream (compressed as cut.contentEncoding says); logCode and logBody are
// what the proxy log shows (logBody nil: the stream as it arrived).
func analyzeCutStream(service services.ServiceInterface, llm *models.LLM, app *models.App, cut cutStream, logCode int, logBody, raw, reqBody []byte, r *http.Request, chunks [][]byte, timestamp time.Time) {
	if cut.past {
		r = withoutLedger(r) // it needs the whole answer
	}
	stream, err := decompressResponseBody(raw, cut.contentEncoding)
	if err != nil {
		// A compressed stream cut off mid-block may not decompress: it is
		// charged from the estimate alone.
		logger.Log.Debug().Ctx(reqLogCtx(r)).Msgf("cut stream not decompressed: %v", err)
		stream = nil
		if logBody == nil {
			logBody = undecoded(raw)
		}
	}
	whole, text := wholeEvents(stream, cut.contentType, cut.dialect)

	llm, app, response, perr := parseStream(llm, app, cut, whole, r, chunks)
	if perr != nil {
		logger.Log.Debug().Ctx(reqLogCtx(r)).Msgf("cut stream not parsed, its usage is estimated: %v", perr)
	}
	// A background Responses call is accounted by the native reconciler
	// whatever its stream showed; estimating it here would charge it twice.
	if !backgroundResponses(cut.dialect, reqBody) {
		var estimated bool
		response, estimated = cut.estimate(response, reqBody, text, true, true)
		if estimated {
			r = withoutLedger(r)
			metrics.RecordEstimatedUsage(context.WithoutCancel(r.Context()), string(llm.Vendor), string(cut.reason))
		}
	}
	if logBody == nil {
		logBody = cut.logged(stream, text)
	}
	recordStreamExchange(service, llm, app, response, cut.dialect, logCode, logBody, reqBody, r, timestamp)
}

// analyzeEndedStream records a stream the upstream closed cleanly, which
// streamEnded found whole. When its vendor reported no usage, or a count that
// can't be read, the missing tokens are estimated as for a stream cut short
// (reason no_usage).
func analyzeEndedStream(service services.ServiceInterface, llm *models.LLM, app *models.App, cut cutStream, raw, reqBody []byte, r *http.Request, chunks [][]byte, timestamp time.Time) {
	if cut.past {
		r = withoutLedger(r) // it needs the whole answer
	}
	stream, err := decompressResponseBody(raw, cut.contentEncoding)
	logBody := stream
	if err != nil {
		logger.Log.Error().Ctx(reqLogCtx(r)).Msgf("streaming response not decompressed: %v", err)
		stream, logBody = nil, undecoded(raw)
	}
	framed := sync.OnceValues(func() ([]byte, string) {
		return wholeEvents(stream, cut.contentType, cut.dialect)
	})
	if err == nil && cut.binary() {
		_, text := framed()
		logBody = cut.logged(stream, text)
	}
	llm, app, response, err := parseStream(llm, app, cut, stream, r, chunks)
	// The counts to estimate where the response has none: both when the vendor
	// reported no usage, else those that could not be read. A zero the vendor
	// did report next to another count stays.
	missPrompt, missCompletion := models.MissingUsage(response)
	if err != nil {
		// What can be read of it is still charged.
		if whole, _ := framed(); len(whole) > 0 && !bytes.Equal(whole, stream) {
			missPrompt, missCompletion = true, true // what was left out may have held them
			llm, app, response, err = parseStream(llm, app, cut, whole, r, chunks)
		}
	}
	if err != nil {
		logger.Log.Error().Ctx(reqLogCtx(r)).Msgf("Failed to analyze streaming response, it is logged without the vendor's usage: %v", err)
	}
	if !reportsUsage(response) {
		missPrompt, missCompletion = true, true
	} else { // a negative count is none
		missPrompt = missPrompt || response.GetPromptTokens() < 0
		missCompletion = missCompletion || response.GetResponseTokens() < 0
	}
	if cut.upstreamStatus >= 200 && cut.upstreamStatus < 300 && (missPrompt || missCompletion) && !backgroundResponses(cut.dialect, reqBody) {
		_, text := framed()
		var estimated bool
		response, estimated = cut.estimate(response, reqBody, text, missPrompt, missCompletion)
		if estimated {
			r = withoutLedger(r)
			metrics.RecordEstimatedUsage(context.WithoutCancel(r.Context()), string(llm.Vendor), string(noUsage))
		}
	}
	logCode := cut.upstreamStatus
	if cut.logCode != 0 {
		logCode = cut.logCode
	}
	if cut.logBody != nil {
		logBody = cut.logBody
	}
	recordStreamExchange(service, llm, app, response, cut.dialect, logCode, logBody, reqBody, r, timestamp)
}

// binary reports Bedrock's binary event stream.
func (c cutStream) binary() bool {
	return newEventFramer(c.contentType).wire == wireEventStream
}

// logged is a stream as the proxy log shows it: a binary one by its text.
func (c cutStream) logged(stream []byte, text string) []byte {
	if c.binary() {
		return []byte(text)
	}
	return stream
}

// parseStream reads a stream with the vendor's parser. One the parser refuses
// has no response, and keeps the llm and app it came with.
func parseStream(llm *models.LLM, app *models.App, cut cutStream, stream []byte, r *http.Request, chunks [][]byte) (*models.LLM, *models.App, models.ITokenResponse, error) {
	if cut.binary() {
		var usage bedrockUsage
		for _, ev := range newEventFramer(cut.contentType).feed(stream) {
			usage.read(ev)
		}
		return llm, app, &usage, nil
	}
	parsedLLM, parsedApp, response, err := switches.AnalyzeStreamingResponse(llm, app, cut.upstreamStatus, stream, r, chunks)
	if err != nil {
		return llm, app, nil, err
	}
	return parsedLLM, parsedApp, response, nil
}

// reportsUsage reports a response that carries any token count.
func reportsUsage(response models.ITokenResponse) bool {
	return response != nil && (response.GetPromptTokens() > 0 || response.GetResponseTokens() > 0 ||
		response.GetCacheWritePromptTokens() > 0 || response.GetCacheReadPromptTokens() > 0)
}

// streamEnded reports whether a stream the upstream closed cleanly reached
// its end: a dialect whose streams end with an event saying so must have
// sent it, else the upstream closed the stream before its end and it was
// cut short like a broken connection. raw is the stream as it arrived
// (compressed as cut.contentEncoding says); one that does not decompress was
// cut off mid-block. Dialects without such an event, and an upstream's error
// answer (not 2xx), always ended.
func streamEnded(raw []byte, cut cutStream) bool {
	if cut.upstreamStatus < 200 || cut.upstreamStatus >= 300 || !cut.dialect.marksItsEnd() {
		return true
	}
	ended, _ := readStreamEnd(raw, cut)
	return ended
}

// streamWhole reports that a stream the upstream broke off had arrived with
// its end first. A dialect without an end event cannot tell. For a JSON array
// the end is its closing bracket, which streamEnded does not look for.
func streamWhole(raw []byte, cut cutStream) bool {
	if !cut.dialect.marksItsEnd() {
		return false
	}
	ended, closed := readStreamEnd(raw, cut)
	return closed && (ended || cut.upstreamStatus < 200 || cut.upstreamStatus >= 300)
}

// readStreamEnd reads a stream as it arrived for its dialect's end event
// (ended), and for the closing bracket of one framed as a JSON array (closed;
// true for other wires).
func readStreamEnd(raw []byte, cut cutStream) (ended, closed bool) {
	stream, err := decompressResponseBody(raw, cut.contentEncoding)
	if err != nil {
		return false, false
	}
	f := newEventFramer(cut.contentType)
	events := f.feed(stream)
	// A last event without its terminator is relayed to the client as an
	// event too (a tail cut off mid-way does not parse, so never ends it).
	if ev := f.flush(); ev != nil {
		events = append(events, *ev)
	}
	closed = f.wire != wireJSONArray || f.closed
	// The end event is among the last: search from there.
	for i := len(events) - 1; i >= 0; i-- {
		if cut.dialect.ends(events[i]) {
			return true, closed
		}
	}
	return false, closed
}

// wholeEvents returns the whole events of a stream, as the vendor's parser
// reads a complete stream, and the text they carry. A last event cut off
// mid-way is left out, and so is an element of a JSON array that is not JSON:
// with it the array could not be read at all.
func wholeEvents(stream []byte, contentType string, dialect streamDialect) ([]byte, string) {
	f := newEventFramer(contentType)
	events := f.feed(stream)
	var whole bytes.Buffer
	var text strings.Builder
	if f.wire == wireJSONArray {
		// The array's elements, closed again.
		whole.WriteByte('[')
		for _, ev := range events {
			if !json.Valid(ev.data) {
				continue
			}
			if whole.Len() > 1 {
				whole.WriteByte(',')
			}
			whole.Write(ev.data)
		}
		whole.WriteByte(']')
	} else {
		for _, ev := range events {
			whole.Write(ev.raw)
		}
	}
	for _, ev := range events {
		text.WriteString(dialect.text(ev))
	}
	return whole.Bytes(), text.String()
}

// undecoded is what the proxy log shows of a body that did not decompress: the
// body itself when it is text after all, else its start in base64, because a
// text column takes no other bytes.
func undecoded(raw []byte) []byte {
	if utf8.Valid(raw) && bytes.IndexByte(raw, 0) < 0 {
		return raw
	}
	raw = raw[:min(len(raw), maxBodySize/4*3-64)]
	return append([]byte("not decompressed, base64: "), base64.StdEncoding.EncodeToString(raw)...)
}

// withEstimatedUsage fills in the tokens response lacks: the prompt's from
// the request when it reports none, the completion's from text when it
// reports none and text is not empty, each only when asked for. It reports
// whether it estimated any. An estimated response is charged at list price
// (any service tier the vendor reported is dropped).
func withEstimatedUsage(response models.ITokenResponse, reqBody []byte, text string, prompt, completion bool) (models.ITokenResponse, bool) {
	g := &responses.GenericResponse{Choices: 1}
	if response != nil {
		g.Model = response.GetModel()
		g.Choices = max(response.GetChoiceCount(), 1)
		g.ToolCalls = response.GetToolCount()
		g.PromptTokens = max(response.GetPromptTokens(), 0)
		g.CompletionTokens = max(response.GetResponseTokens(), 0)
		g.CacheWritePromptTokens = response.GetCacheWritePromptTokens()
		g.CacheReadPromptTokens = response.GetCacheReadPromptTokens()
		g.CacheWrite1hPromptTokens = models.CacheWrite1hPromptTokens(response)
		g.ReasoningTokens = models.ReasoningTokens(response)
	}
	estimated := false
	if prompt && g.PromptTokens == 0 && g.CacheWritePromptTokens == 0 && g.CacheReadPromptTokens == 0 {
		if n := estimateTokens(requestText(reqBody)); n > 0 {
			g.PromptTokens, estimated = n, true
		}
	}
	if completion && g.CompletionTokens == 0 && text != "" {
		if n := estimateTokens(text); n > 0 {
			// The estimate counts the text only, so it says nothing of reasoning.
			g.CompletionTokens, g.ReasoningTokens, estimated = n, nil, true
		}
	}
	if !estimated {
		return response, false
	}
	return g, true
}

// backgroundResponses reports a Responses request that asks for a
// background response. background is a Responses field only: any other
// dialect's upstream may ignore it, so it never spares a stream the
// estimate there.
func backgroundResponses(dialect streamDialect, reqBody []byte) bool {
	if dialect != "openai_responses" {
		return false
	}
	var req struct {
		Background bool `json:"background"`
	}
	return json.Unmarshal(reqBody, &req) == nil && req.Background
}

// requestText is the text of a request body for a prompt estimate: its JSON
// string values, without inline binary content (data: URLs and long base64
// strings such as images, audio and files), which would count as far more
// tokens than the vendor bills for them. Any other text counts, however long
// and whatever its script or spacing (CJK text has no spaces). A body that
// is not JSON is counted whole.
func requestText(reqBody []byte) string {
	var v any
	if json.Unmarshal(reqBody, &v) != nil {
		return string(reqBody)
	}
	var b strings.Builder
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			if strings.HasPrefix(t, "data:") || (len(t) > 512 && base64Text(t)) {
				return
			}
			b.WriteString(t)
			b.WriteByte('\n')
		case []any:
			for _, e := range t {
				walk(e)
			}
		case map[string]any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}

// base64Text reports a string made only of the base64 alphabets' bytes
// (standard and URL-safe, with padding).
func base64Text(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '+' || c == '/' || c == '=' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// estimateEncoding is the tiktoken encoding of the estimates. It is loaded
// once, in the background: its rank file may have to be downloaded, and an
// install without internet access must not hold up analysis on it.
var estimateEncoding struct {
	once sync.Once
	done chan struct{}
	enc  *tiktoken.Tiktoken
	// waited is set once an estimate has waited out estimateEncodingWait:
	// later ones do not wait again while the load hangs.
	waited atomic.Bool
}

// estimateEncodingWait bounds how long an estimate waits for the encoding
// to load; after that it falls back to four bytes a token, and once one
// estimate has waited that long the next ones do not wait.
var estimateEncodingWait = 2 * time.Second

func loadEstimateEncoding() *tiktoken.Tiktoken {
	estimateEncoding.once.Do(func() {
		estimateEncoding.done = make(chan struct{})
		go func() {
			defer close(estimateEncoding.done)
			enc, err := tiktoken.GetEncoding("cl100k_base")
			if err != nil {
				logger.Log.Warn().Err(err).Msg("token estimates use four bytes a token: tiktoken encoding not loaded")
				return
			}
			estimateEncoding.enc = enc
		}()
	})
	if estimateEncoding.waited.Load() {
		select {
		case <-estimateEncoding.done:
			return estimateEncoding.enc
		default:
			return nil
		}
	}
	select {
	case <-estimateEncoding.done:
		return estimateEncoding.enc
	case <-time.After(estimateEncodingWait):
		estimateEncoding.waited.Store(true)
		return nil
	}
}

// estimateTokens estimates the tokens of s.
func estimateTokens(s string) int {
	if s == "" {
		return 0
	}
	if enc := loadEstimateEncoding(); enc != nil {
		return len(enc.Encode(s, nil, nil))
	}
	return max(1, (len(s)+3)/4)
}
