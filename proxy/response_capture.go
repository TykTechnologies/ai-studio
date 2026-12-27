package proxy

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strings"
)

// responseCapture passes an answer on that nothing has to read first, and keeps
// what is needed to charge it.
//
// A JSON answer goes out once it has arrived whole, so that its usage is the
// charge whatever the client does with it. One over the limit goes out from
// there on as it arrives, and any other answer, such as audio, from the start.
// A client that leaves one of those is charged from its usage only if the whole
// of it had arrived, else an estimate of the prompt and of the text that had
// arrived. Audio and images have neither usage nor text to charge.
type responseCapture struct {
	http.ResponseWriter
	answerBuffer
	ctx        context.Context
	statusCode int
	header     http.Header
	held       bool // nothing has gone out yet
	sent       bool // part of the answer has
	stalled    bool // the time limit passed while the client took no more
}

func newResponseCapture(ctx context.Context, w http.ResponseWriter) *responseCapture {
	return &responseCapture{
		ResponseWriter: w,
		answerBuffer:   newAnswerBuffer(),
		ctx:            ctx,
		header:         make(http.Header),
	}
}

func (rc *responseCapture) Header() http.Header {
	return rc.header
}

func (rc *responseCapture) WriteHeader(statusCode int) {
	rc.statusCode = statusCode
	if statusCode >= http.StatusOK && isJSON(rc.header.Get("Content-Type")) {
		rc.held = true
		return
	}
	rc.writeHeader()
}

func isJSON(contentType string) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

func (rc *responseCapture) writeHeader() {
	for k, v := range rc.header {
		rc.ResponseWriter.Header()[k] = v
	}
	rc.ResponseWriter.WriteHeader(rc.statusCode)
}

func (rc *responseCapture) Write(b []byte) (int, error) {
	if rc.held && rc.buffer.Len()+len(b) > rc.limit {
		if err := rc.release(); err != nil {
			return 0, err
		}
	}
	rc.add(b, rc.header.Get("Content-Encoding"))
	if rc.held {
		return len(b), nil
	}
	return rc.send(b)
}

// release sends what is held.
func (rc *responseCapture) release() error {
	if !rc.held {
		return nil
	}
	rc.held = false
	rc.writeHeader()
	if rc.buffer.Len() == 0 {
		return nil
	}
	_, err := rc.send(rc.buffer.Bytes())
	return err
}

func (rc *responseCapture) send(b []byte) (int, error) {
	inTime := rc.ctx.Err() == nil
	n, err := rc.ResponseWriter.Write(b)
	rc.sent = rc.sent || n > 0
	rc.stalled = rc.stalled || inTime && errors.Is(rc.ctx.Err(), context.DeadlineExceeded)
	return n, err
}
