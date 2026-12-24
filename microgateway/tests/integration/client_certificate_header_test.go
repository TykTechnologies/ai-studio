//go:build !enterprise

// tests/integration/client_certificate_header_test.go
//
// TAS-84 znqr.65 (R10): an X.509-SVID passed on by a load balancer, on a
// Microgateway that serves plain HTTP, with a stand-in for the Enterprise
// validator.
package integration

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestEdge_ClientCertificateHeader(t *testing.T) {
	ca := newTestAuthority(t)
	tokenauth.Register(func() tokenauth.Validator { return certificateValidator{ca: ca.pool} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	authidentity.RegisterRequirementsEnforcer(func(r authidentity.Requirements, c *authidentity.IdentityContext) *authidentity.Error {
		return r.Check(c)
	})
	t.Cleanup(func() { authidentity.RegisterRequirementsEnforcer(nil) })
	var db *gorm.DB
	var denied denials
	apply := func(snap *pb.ConfigurationSnapshot) {
		snap.Version, snap.SnapshotTime = fmt.Sprint(time.Now().UnixNano()), timestamppb.Now()
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snap))
	}
	baseURL, backend := setupTrafficTestContainer(t, func(cfg *config.Config) {
		cfg.Server.SPIFFEX509Header, cfg.Server.SPIFFEX509HeaderFormat = "X-Client-Cert", config.SPIFFEX509HeaderPEM
		cfg.Server.SPIFFEX509TrustedProxies = []string{"127.0.0.2"}
	}, func(c *services.ServiceContainer, d *gorm.DB, llm *mgwdb.LLM, _ *mgwdb.App) {
		db = d
		store, err := services.NewTokenBindingStore(d)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		c.TokenBindings = store
		c.IdentityDenied = denied.add
		store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: workloadID, AppId: 21}, {SpiffeId: nestedWorkloadID, AppId: 21}}}})
		created := timestamppb.New(time.Now().Add(-time.Hour))
		apply(&pb.ConfigurationSnapshot{
			Llms: []*pb.LLMConfig{{Id: 11, Name: "open", Slug: "open", Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true}},
				{Id: 16, Name: "shallow", Slug: "shallow", Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
					IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true},
					IdentityRequirements: &pb.IdentityRequirements{MaxDelegationDepth: 1}}},
			Apps: []*pb.AppConfig{{Id: 21, Name: "bot", IsActive: true, LlmIds: []uint32{11, 16}, CreatedAt: created, UpdatedAt: created}},
			AgentApps: []*pb.AgentAppConfig{{AppId: 21, Status: models.AgentStatusActive,
				Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: workloadID}, {Kind: models.AppBindingSPIFFE, Value: nestedWorkloadID}}}},
		})
	})
	t.Cleanup(func() { apply(&pb.ConfigurationSnapshot{}) })

	// post sends a request from an address of this machine.
	post := func(from, route, header string) (int, string) {
		t.Helper()
		dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		}}}
		req, err := http.NewRequest(http.MethodPost, baseURL+route, bytes.NewReader([]byte(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`)))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if header != "" {
			req.Header.Set("X-Client-Cert", header)
		}
		resp, err := client.Do(req)
		if err != nil && from == "127.0.0.2" {
			t.Skipf("this machine has no second loopback address: %v", err)
		}
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}
	headerOf := func(spiffeID string) string {
		return url.PathEscape(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.svid(t, spiffeID, time.Hour).Certificate[0]})))
	}
	header := headerOf(workloadID)
	const lb, client = "127.0.0.2", "127.0.0.1"
	for _, route := range []string{"/llm/call/open/v1/chat/completions", "/ai/open/v1/chat/completions"} {
		status, body := post(lb, route, header)
		assert.Equal(t, http.StatusOK, status, "%s: %s", route, body)
		before := backend.GetRequestCount()
		for name, r := range map[string]struct{ from, header string }{
			"sent by the client itself": {client, header},
			"no certificate":            {lb, ""},
			"malformed":                 {lb, "x"},
		} {
			status, body = post(r.from, route, r.header)
			assert.Equal(t, http.StatusUnauthorized, status, "%s, %s: %s", route, name, body)
		}
		assert.Equal(t, before, backend.GetRequestCount(), "not sent to the vendor")
	}
	assert.Empty(t, denied.take(), "an invalid credential is not a requirement's refusal")

	// A refused workload is reported for the audit trail as on the gateway's
	// own mTLS connections.
	for _, route := range []string{"/llm/call/shallow/v1/chat/completions", "/ai/shallow/v1/chat/completions"} {
		status, body := post(lb, route, headerOf(nestedWorkloadID))
		assert.Equal(t, http.StatusForbidden, status, "%s: %s", route, body)
		denied.nestedWorkloadRefusal(t, 16)
	}
}
