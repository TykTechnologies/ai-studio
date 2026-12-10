package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/stretchr/testify/assert"
)

// The gateway server bounds slow-header (Slowloris) clients, never for
// longer than its ReadTimeout.
func TestNewHTTPServer_ReadHeaderTimeout(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", 8081
	cfg.Server.ReadTimeout = 300 * time.Second
	srv := newHTTPServer(cfg, http.NotFoundHandler())
	assert.Equal(t, 30*time.Second, srv.ReadHeaderTimeout)
	assert.Equal(t, 300*time.Second, srv.ReadTimeout)
	assert.Equal(t, "127.0.0.1:8081", srv.Addr)

	cfg.Server.ReadTimeout = 10 * time.Second
	assert.Equal(t, 10*time.Second, newHTTPServer(cfg, nil).ReadHeaderTimeout)
}
