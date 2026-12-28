package proxy

import (
	"errors"
	"io"
	"net/http"
	"net/http/httputil"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// bodyReadError remembers the error that ended the read of a vendor's body, or
// that its end was reached. It is read once the body is no longer in use.
type bodyReadError struct {
	err   error
	whole bool
}

func (e *bodyReadError) watch(resp *http.Response) {
	if resp.StatusCode != http.StatusSwitchingProtocols { // that body must stay an io.ReadWriteCloser
		resp.Body = &watchedBody{resp.Body, e}
	}
}

type watchedBody struct {
	io.ReadCloser
	seen *bodyReadError
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.seen.whole = true
	} else if err != nil {
		b.seen.err = err
	}
	return n, err
}

var errClientGone = errors.New("the client left before the end of the answer")

// serveUpstream runs httpProxy and reports whether the vendor's answer
// arrived whole. When its body breaks off or a limit cuts it, ReverseProxy
// panics to abort the client's answer, which would skip the analysis that
// follows, so the failed call is recorded here on the way out: 504 for a
// limit, 502 for a vendor that broke off. status gets the same value. A client
// that left, or took the answer too slowly for the time limit, is recorded as
// such once it has part of the answer. That shows either in the read, which is
// canceled with the request, or in a write that fails, on which ReverseProxy
// panics. An answer of which part went out is charged for a limit too, and a
// stream always, as on the streaming route.
func (p *Proxy) serveUpstream(httpProxy *httputil.ReverseProxy, w http.ResponseWriter, r *http.Request, read *bodyReadError,
	llm *models.LLM, app *models.App, reqBody []byte, status *int) (whole bool) {
	defer func() {
		err := read.err
		if err == nil && whole {
			return
		}
		whole = false
		var end streamEnd
		if err != nil {
			end = failedStreamEnd(r, err)
		} else {
			end, err = goneStreamEnd(r), errClientGone
		}
		c, _ := w.(*responseCapture)
		partOut := c != nil && c.sent
		if partOut && c.stalled && end.timedOut() {
			end = streamClientLeft
		}
		noteStreamEnd(r, string(llm.Vendor), end)
		var answer answerBuffer
		if b, ok := w.(*bufferedResponseCapture); ok {
			answer = b.answerBuffer
		} else if c != nil {
			answer = c.answerBuffer
		}
		streamed := answer.streamType != ""
		if end == streamClientLeft {
			if partOut || streamed {
				p.analyzePassedOn(llm, app, answer, read.whole, answer.statusCode, end.cutReason(), reqBody, r)
			}
			return
		}
		tellOuterHop(r, end)
		failed := end.logStatus()
		*status = failed
		if partOut && end.timedOut() || streamed {
			p.analyzePassedOn(llm, app, answer, false, failed, end.cutReason(), reqBody, r)
			return
		}
		body := upstreamFailureBody(failed, err)
		p.goAnalyzeFor(r, func() {
			p.analyzeResponse(llm, app, failed, body, reqBody, r)
		})
	}()
	httpProxy.ServeHTTP(w, r)
	return true
}
