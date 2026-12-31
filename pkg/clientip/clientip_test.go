package clientip

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func logged(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&b)
	t.Cleanup(func() { log.Logger = old })
	return &b
}

func TestOf(t *testing.T) {
	const (
		proxies = "203.0.113.0/24, 10.0.0.5"
		warns   = true
	)
	for name, tc := range map[string]struct {
		setting, peer string
		header        []string
		want          string
		warns         bool
	}{
		"no proxy":                                 {"", "198.51.100.7:4000", nil, "198.51.100.7", false},
		"no proxy, the client names an address":    {"", "198.51.100.7:4000", []string{"1.1.1.1"}, "198.51.100.7", warns},
		"private proxy":                            {"", "10.1.2.3:4000", []string{"198.51.100.7"}, "198.51.100.7", false},
		"private proxy, the client named another":  {"", "10.1.2.3:4000", []string{"1.1.1.1, 198.51.100.7"}, "198.51.100.7", false},
		"private proxy adds a header of its own":   {"", "10.1.2.3:4000", []string{"1.1.1.1", "198.51.100.7"}, "198.51.100.7", false},
		"private proxy without the header":         {"", "10.1.2.3:4000", nil, "10.1.2.3", false},
		"a client in the private network":          {"", "10.1.2.3:4000", []string{"192.168.0.9"}, "192.168.0.9", false},
		"two proxies":                              {"", "10.1.2.3:4000", []string{"198.51.100.7, 10.0.0.5"}, "10.0.0.5", warns},
		"shared address space":                     {"", "100.64.0.9:4000", []string{"198.51.100.7"}, "198.51.100.7", false},
		"loopback":                                 {"", "[::1]:4000", []string{"198.51.100.7"}, "198.51.100.7", false},
		"IPv4 written as IPv6":                     {"", "[::ffff:10.1.2.3]:4000", []string{"::ffff:198.51.100.7"}, "198.51.100.7", false},
		"with a port":                              {"", "10.1.2.3:4000", []string{"1.1.1.1, 198.51.100.7:5123"}, "198.51.100.7", false},
		"IPv6 with a port":                         {"", "10.1.2.3:4000", []string{"[2001:db8::1]:5123"}, "2001:db8::1", false},
		"the last one is no address":               {"", "10.1.2.3:4000", []string{"1.1.1.1, unknown"}, "10.1.2.3", false},
		"the last one is empty":                    {"", "10.1.2.3:4000", []string{"1.1.1.1,"}, "10.1.2.3", false},
		"set: two proxies":                         {proxies, "10.0.0.5:4000", []string{"1.1.1.1, 198.51.100.7, 203.0.113.8"}, "198.51.100.7", false},
		"set: public proxy":                        {proxies, "203.0.113.8:4000", []string{"198.51.100.7"}, "198.51.100.7", false},
		"set: a private sender that is not listed": {proxies, "10.1.2.3:4000", []string{"198.51.100.7"}, "10.1.2.3", warns},
		"set: only proxies":                        {proxies, "10.0.0.5:4000", []string{"203.0.113.8"}, "203.0.113.8", false},
		"set: no address behind the last proxy":    {proxies, "10.0.0.5:4000", []string{"1.1.1.1, unknown, 203.0.113.8"}, "203.0.113.8", false},
		"set: no header":                           {proxies, "10.0.0.5:4000", nil, "10.0.0.5", false},
		"none":                                     {"None", "10.1.2.3:4000", []string{"198.51.100.7"}, "10.1.2.3", false},
	} {
		t.Run(name, func(t *testing.T) {
			out := logged(t)
			r, err := Parse(tc.setting)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.peer
			// Only X-Forwarded-For counts: a proxy that sets it passes these on.
			req.Header.Set("X-Real-IP", "9.9.9.9")
			req.Header.Set("Forwarded", "for=9.9.9.9")
			for _, h := range tc.header {
				req.Header.Add("X-Forwarded-For", h)
			}
			assert.Equal(t, tc.want, r.Of(req).String())
			assert.Equal(t, tc.warns, out.Len() > 0, out.String())
			if tc.warns {
				assert.Contains(t, out.String(), "TRUSTED_PROXIES")
				assert.NotContains(t, out.String(), "1.1.1.1")
			}

			// The same through gin, on every route and without one.
			for _, path := range []string{"/", "/missing"} {
				engine := gin.New()
				require.NoError(t, r.Install(engine))
				var got string
				engine.GET("/", func(c *gin.Context) { got = c.ClientIP() })
				engine.NoRoute(func(c *gin.Context) { got = c.ClientIP() })
				again := req.Clone(context.Background())
				again.URL.Path = path
				engine.ServeHTTP(httptest.NewRecorder(), again)
				assert.Equal(t, tc.want, got, path)
				assert.Equal(t, []string{tc.want}, again.Header.Values("X-Forwarded-For"))
			}

			engine := gin.New()
			engine.Use(r.Middleware(func(*http.Request) (netip.Addr, bool) { return netip.Addr{}, false }))
			var got string
			engine.GET("/", func(c *gin.Context) {
				got = FromRequest(c.Request)
				assert.Equal(t, tc.header, c.Request.Header.Values("X-Forwarded-For"), "plugins get the headers as they came")
			})
			engine.ServeHTTP(httptest.NewRecorder(), req.Clone(context.Background()))
			assert.Equal(t, tc.want, got)
		})
	}
}

// The client decides how long the header is. That costs no memory, and gives it
// no address of its choice.
func TestOf_LongHeader(t *testing.T) {
	const proxies, size = "10.0.0.0/8", 1_000_000
	fill := func(entry string) string { return strings.Repeat(entry+",", size/(len(entry)+1)) }
	for name, tc := range map[string]struct{ setting, header, want string }{
		"unset":                        {"", fill("a") + "198.51.100.7", "198.51.100.7"},
		"set":                          {proxies, fill("a") + "198.51.100.7", "198.51.100.7"},
		"set, commas":                  {proxies, fill("") + "10.0.0.7", "10.0.0.7"},
		"set, the names of proxies":    {proxies, "1.1.1.1," + fill("10.0.0.9") + "198.51.100.7", "198.51.100.7"},
		"set, a client in their range": {proxies, "1.1.1.1," + fill("10.0.0.9") + "10.0.0.7", "10.0.0.7"},
		"set, one long entry":          {proxies, strings.Repeat("1", size), "10.0.0.5"},
		"set, long after a proxy":      {proxies, strings.Repeat("1", size) + ",10.0.0.7", "10.0.0.7"},
		"set, only spaces":             {proxies, strings.Repeat(" ", size), "10.0.0.5"},
		"set, 31 proxies":              {proxies, "198.51.100.7" + strings.Repeat(",10.0.0.9", maxEntries-1), "198.51.100.7"},
		"set, 32 proxies":              {proxies, "198.51.100.7" + strings.Repeat(",10.0.0.9", maxEntries-1) + ",10.0.0.7", "10.0.0.7"},
	} {
		t.Run(name, func(t *testing.T) {
			logged(t)
			r, err := Parse(tc.setting)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = "10.0.0.5:4000"
			req.Header.Set("X-Forwarded-For", tc.header)
			assert.Equal(t, tc.want, r.Of(req).String())
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range 100 {
				r.Of(req)
			}
			runtime.ReadMemStats(&after)
			assert.Less(t, (after.TotalAlloc-before.TotalAlloc)/100, uint64(4096), "bytes for each request")
		})
	}
}

func TestOf_UnixSocket(t *testing.T) {
	r, err := Parse("none")
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "@"
	req.Header.Set("X-Forwarded-For", "1.1.1.1, 198.51.100.7")
	assert.False(t, r.Of(req).IsValid(), "without the socket nobody is believed")
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "/run/x", Net: "unix"}))
	assert.Equal(t, "198.51.100.7", r.Of(req).String())
}

func TestWarn_OnceAnHour(t *testing.T) {
	out := logged(t)
	r, err := Parse("")
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.7:4000"
	req.Header.Set("X-Forwarded-For", "1.1.1.1")
	for range 5 {
		r.Of(req)
	}
	assert.Equal(t, 1, strings.Count(out.String(), "\n"))
	assert.Contains(t, out.String(), `"sender":"198.51.100.7"`)
	r.warned.Add(-int64(61 * 60 * 1e9))
	r.Of(req)
	assert.Equal(t, 2, strings.Count(out.String(), "\n"))
}

func TestParse(t *testing.T) {
	for _, bad := range []string{"10.0.0.0/33", "lb.example.com", "10.0.0.1 10.0.0.2", "0.0.0.0/0", "::/0", "0.0.0.0/1", "10.0.0.0/7", "2000::/15", ",", "none,10.0.0.1", "::ffff:10.0.0.1", "fe80::1%eth0"} {
		_, err := Parse(bad)
		assert.ErrorContains(t, err, "TRUSTED_PROXIES", bad)
	}
	for value, want := range map[string]string{
		"": "not set", " ": "not set", "none": "none", "10.0.0.7/8, 2001:db8::1,": "10.0.0.0/8, 2001:db8::1/128",
	} {
		r, err := Parse(value)
		require.NoError(t, err, value)
		assert.Contains(t, r.String(), want)
	}
}

func TestFromRequest_WithoutTheMiddleware(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.7:4000"
	req.Header.Set("X-Forwarded-For", "1.1.1.1")
	assert.Equal(t, "198.51.100.7", FromRequest(req))
	req.RemoteAddr = ""
	assert.Empty(t, FromRequest(req))
}
