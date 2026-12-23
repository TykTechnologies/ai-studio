package proxy

import (
	"net/http"
	"time"

	"github.com/rs/zerolog/log"
)

// abortStream breaks off the client's stream as the upstream broke off its
// own: the client's connection closes without the end of the body (HTTP/2:
// the stream is reset). Ended normally, an answer that stops in the middle
// reads as a whole one, and some coding agents then ask again without a limit.
//
// It is the last thing a handler does, once the exchange is recorded. What was
// written and flushed before still reaches the client.
//
// A write deadline in the past does this without a panic, so every middleware
// finishes, and no recovery around the handler turns it into a normal end.
// Every writer the gateway puts around the server's has an Unwrap for it.
// Behind one that does not, http.ErrAbortHandler is left, under the condition
// httputil.ReverseProxy has for it: a net/http server is known to recover it.
// On another server stack the panic could end the process, so there the stream
// ends normally, and the log says so.
func abortStream(w http.ResponseWriter, r *http.Request) {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(-time.Second))
	if err == nil {
		return
	}
	if r.Context().Value(http.ServerContextKey) == nil {
		log.Error().Ctx(r.Context()).Err(err).Msg("Cannot break off the client's stream on this server; it ends normally though the upstream's broke")
		return
	}
	log.Warn().Ctx(r.Context()).Err(err).Msg("Cannot expire the client's connection; aborting the handler")
	panic(http.ErrAbortHandler)
}
