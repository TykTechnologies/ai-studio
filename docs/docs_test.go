package docs

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
)

func TestHandler(t *testing.T) {
	site := fstest.MapFS{}
	for _, name := range []string{"index.html", "404.html", "api-examples.html", "docs/tyk-ai-install.html", "docs/v2.4.html", "assets/app.js", "logo.png"} {
		site[name] = &fstest.MapFile{Data: []byte(name)}
	}
	// Through a mux, as Start serves it.
	mux := http.NewServeMux()
	mux.Handle("/", newHandler(site))

	const install = "/ai-studio/docs/tyk-ai-install.html"
	for _, tc := range []struct {
		target   string
		status   int
		location string // of a redirect
		body     string // of a 200
	}{
		// Pages.
		{"/docs/tyk-ai-install", 302, install, ""},
		{"/ai-studio/docs/tyk-ai-install", 302, install, ""},
		{"/docs/tyk-ai-install.html", 200, "", "docs/tyk-ai-install.html"},
		{install, 200, "", "docs/tyk-ai-install.html"},
		{"/api-examples", 302, "/ai-studio/api-examples.html", ""},
		{"/docs/v2.4", 302, "/ai-studio/docs/v2.4.html", ""},
		{"/docs/tyk-ai-install?a=b%2Fc", 302, install + "?a=b%2Fc", ""},

		// The home page and assets.
		{"/", 200, "", "index.html"},
		{"/ai-studio", 200, "", "index.html"},
		{"/ai-studio/", 200, "", "index.html"},
		{"/index.html", 301, "./", ""},
		{"/ai-studio/index.html", 301, "./", ""},
		{"/logo.png", 200, "", "logo.png"},
		{"/ai-studio/assets/app.js", 200, "", "assets/app.js"},

		// No such page.
		{"/docs/nope", 404, "", ""},
		{"/ai-studio/docs/nope.html", 404, "", ""},
		{"/ai-studiodocs/tyk-ai-install", 404, "", ""},
		{"/docs/tyk-ai-install.html.html", 404, "", ""},
		{"/docs/tyk-ai-install/", 404, "", ""},

		// Never to another host.
		{"/%5Cexample.com", 404, "", ""},
		{"/%5Cexample.com/docs/tyk-ai-install", 404, "", ""},
		{"/ai-studio/%5C%5Cexample.com/docs/tyk-ai-install", 404, "", ""},
		{"/https:%2F%2Fexample.com/docs/tyk-ai-install", 404, "", ""},
		{"//example.com/docs/tyk-ai-install", 307, "/example.com/docs/tyk-ai-install", ""},
		{"/%2Fexample.com/docs/tyk-ai-install", 404, "", ""},
		{"/ai-studio//example.com/docs/tyk-ai-install", 307, "/ai-studio/example.com/docs/tyk-ai-install", ""},
		{"/ai-studio/%2F%2Fexample.com/docs/tyk-ai-install", 404, "", ""},
		{"/docs/..%2F..%2Fdocs/tyk-ai-install", 404, "", ""},
	} {
		t.Run(tc.target, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://docs.test"+tc.target, nil)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			assert.Equal(t, tc.status, w.Code)
			assert.Equal(t, tc.location, w.Header().Get("Location"))
			if tc.status == http.StatusOK {
				assert.Equal(t, tc.body, w.Body.String())
			}
		})
	}
}

// A reverse proxy that publishes the site at /ai-studio/ and takes that off
// the address gets every page, without a redirect loop.
func TestHandler_BehindAProxyThatStripsTheBase(t *testing.T) {
	site := fstest.MapFS{}
	for _, name := range []string{"index.html", "docs/a.html", "logo.png"} {
		site[name] = &fstest.MapFile{Data: []byte(name)}
	}
	srv := httptest.NewServer(http.StripPrefix(base, newHandler(site)))
	defer srv.Close()
	for path, want := range map[string]string{
		"/ai-studio/":            "index.html",
		"/ai-studio/index.html":  "index.html",
		"/ai-studio/logo.png":    "logo.png",
		"/ai-studio/docs/a":      "docs/a.html",
		"/ai-studio/docs/a.html": "docs/a.html",
	} {
		resp, err := http.Get(srv.URL + path)
		if !assert.NoError(t, err, path) {
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		assert.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode, path)
		assert.Equal(t, want, string(body), path)
	}
}

// The handler alone, without a mux cleaning the path first.
func TestHandler_UncleanPathsAreNotRedirected(t *testing.T) {
	h := newHandler(fstest.MapFS{"docs/a.html": &fstest.MapFile{}})
	for _, path := range []string{"//docs/a", "//example.com/docs/a", "/ai-studio//docs/a", "/docs/../docs/a", `/\\example.com/docs/a`} {
		r := httptest.NewRequest(http.MethodGet, "http://docs.test/", nil)
		r.URL.Path = path
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		assert.Empty(t, w.Header().Get("Location"), path)
	}
}
