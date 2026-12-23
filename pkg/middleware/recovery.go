package middleware

import (
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

// Recovery answers 500 when a handler panics. Unlike gin.Recovery, which
// dumps the request headers (masking only Authorization), it logs the method,
// route template, request id, panic type and stack only: headers carry
// cookies, API keys and end-user identity (X-Tyk-User-Id, baggage). The panic
// value can quote such data too, so it is logged at debug level only, as in
// safe.CallRedacted.
//
// http.ErrAbortHandler goes on to the server, whose way of breaking off a
// response it is: gin's recovery takes it, and the response would end normally.
// gin's also takes every error of a broken connection for a client that left;
// it can as well be the database's or a vendor's, so here it is logged.
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(http.ErrAbortHandler)
			}
			route := c.FullPath()
			if route == "" {
				route = "(unmatched)"
			}
			id := requestid.FromContext(c.Request.Context())
			log.Error().
				Str("method", c.Request.Method).
				Str("route", route).
				Str("request_id", id).
				Str("panic_type", fmt.Sprintf("%T", recovered)).
				Bytes("stack", debug.Stack()).
				Msg("Recovered from panic in HTTP handler")
			log.Debug().Str("request_id", id).Str("panic", fmt.Sprint(recovered)).Msg("Recovered panic value")
			c.AbortWithStatus(http.StatusInternalServerError)
		}()
		c.Next()
	}
}
