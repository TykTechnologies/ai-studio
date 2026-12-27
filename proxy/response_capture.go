package proxy

import "net/http"

type responseCapture struct {
	http.ResponseWriter
	answerBuffer
	statusCode int
	header     http.Header
	sent       bool // part of the answer went out
}

func newResponseCapture(w http.ResponseWriter) *responseCapture {
	return &responseCapture{
		ResponseWriter: w,
		answerBuffer:   newAnswerBuffer(),
		header:         make(http.Header),
	}
}

func (rc *responseCapture) Header() http.Header {
	return rc.header
}

func (rc *responseCapture) WriteHeader(statusCode int) {
	rc.statusCode = statusCode
	for k, v := range rc.header {
		rc.ResponseWriter.Header()[k] = v
	}
	rc.ResponseWriter.WriteHeader(statusCode)
}

func (rc *responseCapture) Write(b []byte) (int, error) {
	rc.add(b, rc.header.Get("Content-Encoding"))
	n, err := rc.ResponseWriter.Write(b)
	rc.sent = rc.sent || n > 0
	return n, err
}
