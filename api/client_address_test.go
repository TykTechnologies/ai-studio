package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The limit per address counts the address that the nearest proxy saw, not one
// that the client puts into the header.
func TestLoginThrottle_AddressBehindAProxy(t *testing.T) {
	login := func(f *passwordFixture, peer, forwarded string, i int) int {
		body, err := json.Marshal(loginBody(fmt.Sprintf("nobody%d@tyk.io", i), "wrong"))
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = peer + ":40000"
		req.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		return w.Code
	}
	for name, tc := range map[string]struct {
		peer, own, other string // own is what the proxy adds, "" without a proxy
	}{
		"behind a proxy": {"10.0.0.5", ", 198.51.100.7", ", 198.51.100.8"},
		"without one":    {"198.51.100.7", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupPasswordAPI(t)
			n := 0
			for ; n < limitLoginPerIP.Max; n++ {
				require.Equal(t, http.StatusUnauthorized, login(f, tc.peer, fmt.Sprintf("192.0.2.%d", n)+tc.own, n), n)
			}
			assert.Equal(t, http.StatusTooManyRequests, login(f, tc.peer, "192.0.2.200"+tc.own, n), "another address in the header is still the same client")
			if tc.other != "" {
				assert.Equal(t, http.StatusUnauthorized, login(f, tc.peer, "192.0.2.200"+tc.other, n+1), "another client behind the proxy")
			}
		})
	}
}
