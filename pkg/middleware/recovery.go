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
// route template, request id, panic value and stack only: headers carry
// cookies, API keys and end-user identity (X-Tyk-User-Id, baggage).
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
			log.Error().
				Str("method", c.Request.Method).
				Str("route", route).
				Str("request_id", requestid.FromContext(c.Request.Context())).
				Str("panic", fmt.Sprint(recovered)).
				Bytes("stack", debug.Stack()).
				Msg("Recovered from panic in HTTP handler")
			c.AbortWithStatus(http.StatusInternalServerError)
		}()
		c.Next()
	}
}
