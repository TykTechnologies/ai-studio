package httpx

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The proxy of the environment gets the request, except for NO_PROXY hosts.
// In a process of its own: Go reads the variables once.
func TestProxy(t *testing.T) {
	if target := os.Getenv("HTTPX_TEST_TARGET"); target != "" {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		require.NoError(t, err)
		u, err := New().Transport.(*http.Transport).Proxy(req)
		require.NoError(t, err)
		t.Logf("PROXY=%v", u)
		return
	}
	self, err := os.Executable()
	require.NoError(t, err)
	for target, want := range map[string]string{
		"https://studio.example.com": "PROXY=http://proxy.example.com:3128",
		"https://studio.internal":    "PROXY=<nil>",
	} {
		cmd := exec.Command(self, "-test.run=^TestProxy$", "-test.v")
		cmd.Env = append(os.Environ(), "HTTPX_TEST_TARGET="+target, "HTTPS_PROXY=http://proxy.example.com:3128", "NO_PROXY=.internal")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.True(t, strings.Contains(string(out), want), "%s", out)
	}
}

// A certificate authority the operating system trusts is trusted, as one a
// company's TLS-inspecting proxy uses. On Linux, SSL_CERT_FILE names them.
func TestSystemRoots(t *testing.T) {
	if target := os.Getenv("HTTPX_TEST_TARGET"); target != "" {
		res, err := New().Get(target)
		if err == nil {
			res.Body.Close()
		}
		t.Logf("RESULT=%v", err)
		return
	}
	if runtime.GOOS != "linux" {
		t.Skip("the operating system's own store cannot be changed for a test")
	}
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	self, err := os.Executable()
	require.NoError(t, err)
	for file, want := range map[string]string{ca: "RESULT=<nil>", "/dev/null": "certificate signed by unknown authority"} {
		cmd := exec.Command(self, "-test.run=^TestSystemRoots$", "-test.v")
		cmd.Env = append(os.Environ(), "HTTPX_TEST_TARGET="+srv.URL, "SSL_CERT_FILE="+file, "SSL_CERT_DIR=/nonexistent")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.Contains(t, string(out), want)
	}
}

func TestNoRedirect(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	res, err := New().Post(srv.URL, "text/plain", strings.NewReader("token"))
	require.NoError(t, err)
	res.Body.Close()
	assert.Equal(t, http.StatusTemporaryRedirect, res.StatusCode)
	assert.Equal(t, 1, calls)
}

func TestWithDeadline(t *testing.T) {
	ctx, cancel := WithDeadline(context.Background())
	defer cancel()
	d, ok := ctx.Deadline()
	require.True(t, ok)
	assert.InDelta(t, Timeout.Seconds(), time.Until(d).Seconds(), 1)
	short, cancelShort := context.WithTimeout(context.Background(), time.Second)
	defer cancelShort()
	ctx, cancel = WithDeadline(short)
	defer cancel()
	d, _ = ctx.Deadline()
	assert.Less(t, time.Until(d), 2*time.Second)
}
