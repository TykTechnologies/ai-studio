package netguardtest

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lateBody is a request body read past its end only once the response began.
type lateBody struct {
	io.ReadCloser
	begun <-chan struct{}
	reads int
}

func (b *lateBody) Read(p []byte) (int, error) {
	if b.reads++; b.reads > 1 {
		<-b.begun
	}
	return b.ReadCloser.Read(p)
}

// begunWriter tells when the response's first part is with the client.
type begunWriter struct {
	http.ResponseWriter
	begun chan struct{}
	done  bool
}

func (w *begunWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *begunWriter) Flush() {
	w.ResponseWriter.(http.Flusher).Flush()
	if !w.done {
		w.done = true
		close(w.begun)
	}
}

// The server closes a request's body once the response begins. A proxy whose
// transport still reads the body then loses the backend's connection, and with
// it the rest of the answer.
func TestForwardProxy_AnswerBeginsBeforeTheBodyIsRead(t *testing.T) {
	sent := make(chan error, 1) // the request to the backend, as the proxy's transport ended it
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, "one ")
		w.(http.Flusher).Flush()
		if err := <-sent; err != nil {
			t.Logf("the proxy's request ended with: %v", err)
			<-r.Context().Done() // its connection is closed
		}
		_, _ = io.WriteString(w, "two")
	}))
	defer backend.Close()
	p := &ForwardProxy{routes: map[string]string{"vendor.example:80": strings.TrimPrefix(backend.URL, "http://")}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		begun := make(chan struct{})
		r.Body = &lateBody{ReadCloser: r.Body, begun: begun}
		trace := &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) { sent <- i.Err }}
		p.ServeHTTP(&begunWriter{ResponseWriter: w, begun: begun}, r.WithContext(httptrace.WithClientTrace(r.Context(), trace)))
	}))
	defer srv.Close()
	proxyURL, err := url.Parse(srv.URL)
	require.NoError(t, err)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	defer client.CloseIdleConnections()

	resp, err := client.Post("http://vendor.example/", "text/plain", strings.NewReader("hello"))
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Equal(t, "one two", string(body))
}
