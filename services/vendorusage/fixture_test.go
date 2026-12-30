package vendorusage

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
)

const fixtures = "../../testdata/vendor_usage"

// fixture is one request and its answer, as testdata/vendor_usage/README.md
// describes them.
type fixture struct {
	Source   string `json:"source"`
	Verified bool   `json:"verified"`
	Recorded string `json:"recorded"`
	Docs     string `json:"docs"`
	Note     string `json:"note"`
	Request  struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
	} `json:"request"`
	Response struct {
		Status   int               `json:"status"`
		Headers  map[string]string `json:"headers"`
		Body     json.RawMessage   `json:"body"`
		BodyText string            `json:"body_text"`
	} `json:"response"`
}

func loadFixture(t testing.TB, name string) fixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtures, name))
	require.NoError(t, err)
	var f fixture
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&f), name)
	return f
}

func (f fixture) body() string {
	if f.Response.BodyText != "" {
		return f.Response.BodyText
	}
	return string(f.Response.Body)
}

// with replaces a text of the answer, which it must have.
func (f fixture) with(t testing.TB, old, new string) fixture {
	t.Helper()
	var compact bytes.Buffer
	require.NoError(t, json.Compact(&compact, f.Response.Body))
	require.Contains(t, compact.String(), old)
	f.Response.Body = json.RawMessage(strings.ReplaceAll(compact.String(), old, new))
	return f
}

func TestFixtures(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(fixtures, "*", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	date := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	for _, file := range files {
		name, _ := filepath.Rel(fixtures, file)
		t.Run(name, func(t *testing.T) {
			f := loadFixture(t, name)
			assert.Contains(t, []string{"recorded", "published example", "from the docs"}, f.Source)
			assert.Equal(t, f.Source == "recorded", f.Verified, "only a recorded answer is verified")
			assert.Equal(t, f.Verified, f.Recorded != "", "a recorded answer has its day")
			if f.Recorded != "" {
				assert.Regexp(t, date, f.Recorded)
			}
			assert.True(t, f.Verified || f.Docs != "", "what was not seen says where it is from")
			assert.Contains(t, []string{"GET", "POST"}, f.Request.Method)
			assert.True(t, strings.HasPrefix(f.Request.Path, "/") || strings.HasPrefix(f.Request.Path, "https://"), f.Request.Path)
			assert.GreaterOrEqual(t, f.Response.Status, 200)
			assert.False(t, len(f.Response.Body) > 0 && f.Response.BodyText != "", "one body")
			for name, value := range f.Request.Headers {
				if slices.Contains([]string{"x-api-key", "authorization"}, strings.ToLower(name)) {
					assert.Contains(t, value, "<redacted>", "no key in a fixture")
				}
			}
		})
	}
}

// vendorAPI answers like a vendor, and keeps the requests.
type vendorAPI struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
}

func (v *vendorAPI) seen() []*http.Request {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.requests)
}

func newVendorAPI(t testing.TB, answer func(r *http.Request) fixture) *vendorAPI {
	t.Helper()
	netguardtest.AllowInternal(t)
	v := &vendorAPI{}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		v.requests = append(v.requests, r)
		v.mu.Unlock()
		f := answer(r)
		for name, value := range f.Response.Headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(f.Response.Status)
		_, _ = w.Write([]byte(f.body()))
	}))
	t.Cleanup(v.Close)
	return v
}

// sameRequest checks a request against the one that got the fixture's answer.
// Those in ignore can differ.
func sameRequest(t testing.TB, f fixture, r *http.Request, ignore ...string) {
	t.Helper()
	want, err := url.Parse(f.Request.Path)
	require.NoError(t, err)
	assert.Equal(t, f.Request.Method, r.Method)
	assert.Equal(t, want.Path, r.URL.Path)
	wanted, got := want.Query(), r.URL.Query()
	for _, name := range ignore {
		wanted.Del(name)
		got.Del(name)
	}
	assert.Equal(t, wanted, got)
	for name, value := range f.Request.Headers {
		start, _, redacted := strings.Cut(value, "<redacted>")
		if got := r.Header.Get(name); redacted {
			assert.True(t, len(got) > len(start) && strings.HasPrefix(got, start), name)
		} else {
			assert.Equal(t, value, got, name)
		}
	}
}
