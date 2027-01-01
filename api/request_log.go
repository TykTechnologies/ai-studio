package api

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

// redactedQueryParams are values gin's request log must not show
// (TAS-89 QA D4, C-L5): OAuth authorization codes, PKCE values and state.
// /oauth/authorize and the OAuth callbacks carry them in the query.
// repository is an address that a script may have from git, with a credential.
var redactedQueryParams = []string{"code", "code_challenge", "code_verifier", "state", "repository"}

// secretQueryKeyParts mark any other secret-like query key: a key that
// contains one of them is redacted too. This covers client_secret,
// refresh_token, access_token, the password-reset and email-verify token
// (?token=), api_key and the like, on every route.
var secretQueryKeyParts = []string{"token", "secret", "password", "passwd", "key", "signature", "credential", "auth"}

// secretQueryKey reports whether the value of query key k must be redacted.
func secretQueryKey(k string) bool {
	k = strings.ToLower(k)
	if slices.Contains(redactedQueryParams, k) {
		return true
	}
	for _, part := range secretQueryKeyParts {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// requestLogger is gin's request logger with those query values replaced
// by REDACTED. The line is gin's default format, without colours.
func requestLogger() gin.HandlerFunc {
	return gin.LoggerWithConfig(gin.LoggerConfig{Formatter: func(p gin.LogFormatterParams) string {
		return fmt.Sprintf("[GIN] %v | %3d | %13v | %15s | %-7s %#v\n%s",
			p.TimeStamp.Format("2006/01/02 - 15:04:05"), p.StatusCode, p.Latency, p.ClientIP, p.Method, redactQuery(p.Path), p.ErrorMessage)
	}})
}

// personalQueryKey reports whether k is a filter of agent traces that can be
// personal data. Elsewhere, external_id is a resource's id.
func personalQueryKey(path, k string) bool {
	return strings.Contains(path, "/agent-tracing/") && slices.Contains(personalTraceParams, strings.ToLower(k))
}

// redactQuery replaces the values of secret-like and personal keys in path's
// query, also in that of the page in ?next=, which can be /oauth/authorize?state=...
// A query that cannot be parsed is dropped whole.
func redactQuery(path string) string {
	return redactQueryValues(path, func(v string) string {
		// A page inside that page is dropped whole: anybody can send any depth
		// of them.
		return redactQueryValues(v, func(string) string { return "REDACTED" })
	})
}

// redactQueryValues is redactQuery with redactReturn for the values of ?next=.
func redactQueryValues(path string, redactReturn func(string) string) string {
	base, rawQuery, ok := strings.Cut(path, "?")
	if !ok {
		return path
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return base + "?REDACTED"
	}
	changed := false
	for k := range q {
		switch {
		case secretQueryKey(k), personalQueryKey(base, k):
			q[k] = []string{"REDACTED"}
			changed = true
		case k == returnParam:
			for i, v := range q[k] {
				if safe := redactReturn(v); safe != v {
					q[k][i], changed = safe, true
				}
			}
		}
	}
	if !changed {
		return path
	}
	return base + "?" + q.Encode()
}
