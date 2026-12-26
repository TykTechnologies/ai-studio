package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// bodyReadError remembers the error that ended the read of a vendor's body.
// It is read once the body is no longer in use.
type bodyReadError struct{ err error }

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
	if err != nil && !errors.Is(err, io.EOF) {
		b.seen.err = err
	}
	return n, err
}

// serveUpstream runs httpProxy and reports whether the vendor's answer
// arrived whole. When its body breaks off or a limit cuts it, ReverseProxy
// panics to abort the client's answer, which would skip the analysis that
// follows, so the failed call is recorded here on the way out: 504 for a
// limit, 502 for a vendor that broke off. status gets the same value. A client
// that left is not recorded.
func (p *Proxy) serveUpstream(httpProxy *httputil.ReverseProxy, w http.ResponseWriter, r *http.Request, read *bodyReadError,
	llm *models.LLM, app *models.App, reqBody []byte, status *int) (whole bool) {
	defer func() {
		if read.err == nil {
			return
		}
		whole = false
		failed := loopbackAwareTransportStatus(r, read.err)
		if errors.Is(read.err, context.Canceled) && failed != http.StatusGatewayTimeout {
			return // the client left
		}
		*status = failed
		body := upstreamFailureBody(failed, read.err)
		p.goAnalyzeFor(r, func() {
			p.analyzeResponse(llm, app, failed, body, reqBody, r)
		})
	}()
	httpProxy.ServeHTTP(w, r)
	return true
}
