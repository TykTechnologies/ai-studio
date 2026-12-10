package api

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// redactedQueryParams are the OAuth values gin's request log must not show
// (TAS-89 QA D4, C-L5): authorization codes, PKCE values, state, client
// secrets and tokens. /oauth/authorize carries several in its query.
var redactedQueryParams = []string{"code", "code_challenge", "code_verifier", "state", "client_secret", "refresh_token", "access_token"}

// requestLogger is gin's request logger with those query values replaced
// by REDACTED. The line is gin's default format, without colours.
func requestLogger() gin.HandlerFunc {
	return gin.LoggerWithConfig(gin.LoggerConfig{Formatter: func(p gin.LogFormatterParams) string {
		return fmt.Sprintf("[GIN] %v | %3d | %13v | %15s | %-7s %#v\n%s",
			p.TimeStamp.Format("2006/01/02 - 15:04:05"), p.StatusCode, p.Latency, p.ClientIP, p.Method, redactQuery(p.Path), p.ErrorMessage)
	}})
}

// redactQuery replaces the values of redactedQueryParams in path's query.
// A query that cannot be parsed is dropped whole.
func redactQuery(path string) string {
	base, rawQuery, ok := strings.Cut(path, "?")
	if !ok {
		return path
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return base + "?REDACTED"
	}
	changed := false
	for _, k := range redactedQueryParams {
		if _, present := q[k]; present {
			q[k] = []string{"REDACTED"}
			changed = true
		}
	}
	if !changed {
		return path
	}
	return base + "?" + q.Encode()
}
