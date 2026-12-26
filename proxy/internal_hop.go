package proxy

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// internalHopToken is the value InternalRoutingTransport puts in
// hdrInternalHop on the gateway's own /ai/ -> /llm/call/ loopback hop. It is
// random per process, so a client cannot claim to be the gateway by sending
// the header, and neither can a reverse proxy on the same host that forwards
// it (to the gateway such a request also arrives over loopback).
var internalHopToken = newInternalHopToken()

func newInternalHopToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("proxy: reading random bytes for the internal hop token: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// hdrStreamBlocked is the trailer with which the inner hop of the gateway's
// own loopback says a response filter blocked the stream it answered, with
// the block message. The outer hop (the /ai/ bridge and what routes through
// it) reads it whatever its SDK driver made of the error event in the
// stream, so a block always reaches the client, and the tool calls the
// driver assembled are never emitted.
const hdrStreamBlocked = "X-Tyk-Stream-Blocked"

// markStreamBlocked sets the block trailer on a stream answered to the
// gateway's own loopback hop. Other clients get the vendor's error event
// only.
func markStreamBlocked(w http.ResponseWriter, r *http.Request, msg string) {
	if r == nil || !IsInternalHop(r) {
		return
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if msg == "" {
		msg = "blocked by policy"
	}
	w.Header().Set(http.TrailerPrefix+hdrStreamBlocked, msg)
}

// hdrInternalDeadline carries the outer attempt's deadline (Unix
// milliseconds) across the loopback hop, so the inner hop can tell that
// deadline from the outer client leaving (loopbackAwareTransportStatus). It is
// trusted only with the hop token and never leaves for a vendor
// (stripLoopbackMarkers).
const hdrInternalDeadline = "X-Tyk-Internal-Deadline"

// setInternalDeadline puts the loopback request's deadline, if any, in
// hdrInternalDeadline.
func setInternalDeadline(req *http.Request) {
	req.Header.Del(hdrInternalDeadline)
	if dl, ok := req.Context().Deadline(); ok {
		req.Header.Set(hdrInternalDeadline, strconv.FormatInt(dl.UnixMilli(), 10))
	}
}

// outerDeadlinePassed reports whether the outer attempt's deadline carried
// in hdrInternalDeadline has passed, or had when r was cancelled: checks that
// go on after a client has left must not turn it into a timeout. The timeout of
// a streamed attempt, which ends with its first output, is not in the header
// (streamAttempt). Without either, only the client can have ended the attempt.
func outerDeadlinePassed(r *http.Request) bool {
	ms, err := strconv.ParseInt(r.Header.Get(hdrInternalDeadline), 10, 64)
	at := time.Now()
	if hop, _ := r.Context().Value(hopEndKey{}).(*hopEnd); hop != nil {
		if hop.attempt != nil && hop.attempt.expired.Load() {
			return true
		}
		if ns := hop.cancelled.Load(); ns != 0 {
			at = time.Unix(0, ns)
		}
	}
	return err == nil && !at.Before(time.UnixMilli(ms))
}

// IsInternalHop reports whether r is the gateway calling itself on its
// loopback hop: it carries this process's hop token and arrives over a
// loopback connection.
func IsInternalHop(r *http.Request) bool {
	v := r.Header.Get(hdrInternalHop)
	if v == "" || subtle.ConstantTimeCompare([]byte(v), []byte(internalHopToken)) != 1 {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
