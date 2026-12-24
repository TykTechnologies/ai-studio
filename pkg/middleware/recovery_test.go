package middleware

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A panic is answered 500 and logged with the method, route, request id and
// panic type, never the request headers. Debug mode is where gin.Recovery
// dumps the headers, so the test runs in it.
func TestRecovery_LogsNoHeaders(t *testing.T) {
	var buf bytes.Buffer
	prevLog, prevMode := log.Logger, gin.Mode()
	prevOut, prevErr := gin.DefaultWriter, gin.DefaultErrorWriter
	log.Logger = zerolog.New(&buf)
	gin.SetMode(gin.DebugMode)
	gin.DefaultWriter, gin.DefaultErrorWriter = &buf, &buf
	t.Cleanup(func() {
		log.Logger = prevLog
		gin.SetMode(prevMode)
		gin.DefaultWriter, gin.DefaultErrorWriter = prevOut, prevErr
	})

	router := gin.New()
	router.Use(Recovery())
	router.GET("/items/:id", func(c *gin.Context) {
		panic("boom")
	})

	req := httptest.NewRequest(http.MethodGet, "/items/7", nil)
	req = req.WithContext(requestid.WithID(req.Context(), "tyai_req1", ""))
	req.Header.Set("X-Tyk-User-Id", "secret-user-42")
	req.Header.Set("Baggage", "user.id=secret-user-42")
	req.Header.Set("Cookie", "session=secret-cookie")
	req.Header.Set("X-Api-Key", "secret-api-key")
	req.Header.Set("Authorization", "Bearer secret-bearer")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	out := buf.String()
	assert.Contains(t, out, `"method":"GET"`)
	assert.Contains(t, out, `"route":"/items/:id"`)
	assert.Contains(t, out, `"request_id":"tyai_req1"`)
	assert.Contains(t, out, `"panic_type":"string"`)
	for _, secret := range []string{"secret-user-42", "secret-cookie", "secret-api-key", "secret-bearer", "Cookie", "X-Api-Key"} {
		assert.NotContains(t, out, secret)
	}
}

// A handler that aborts breaks off the client's response; it does not end
// normally, nor with a 500.
func TestRecovery_LetsAnAbortThrough(t *testing.T) {
	router := gin.New()
	router.Use(Recovery())
	router.GET("/", func(c *gin.Context) {
		_, _ = c.Writer.WriteString("half")
		c.Writer.Flush()
		panic(http.ErrAbortHandler)
	})
	srv := httptest.NewServer(router)
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, "half", string(body))
}

// A reset connection need not be the client's: the panic is logged and answered.
// Its text is logged at debug level only.
func TestRecovery_LogsABrokenConnection(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	t.Cleanup(func() { log.Logger = prev })
	router := gin.New()
	router.Use(Recovery())
	router.GET("/", func(*gin.Context) { panic(fmt.Errorf("query: %w", syscall.ECONNRESET)) })
	serve := func(level zerolog.Level) string {
		buf.Reset()
		log.Logger = zerolog.New(&buf).Level(level)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		return buf.String()
	}
	const text = "connection reset by peer"
	out := serve(zerolog.InfoLevel)
	assert.Contains(t, out, `"level":"error"`)
	assert.Contains(t, out, `"panic_type":"*fmt.wrapError"`)
	assert.Contains(t, out, "recovery_test.go", "the stack")
	assert.NotContains(t, out, text)
	for _, line := range strings.Split(strings.TrimSpace(serve(zerolog.DebugLevel)), "\n") {
		assert.Equal(t, strings.Contains(line, `"level":"debug"`), strings.Contains(line, text), line)
	}
}
