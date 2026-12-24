//go:build !enterprise

// tests/integration/workload_identity_test.go
//
// TAS-84 znqr.49 (R10): a workload's JWT-SVID on the LLM routes of the
// assembled Microgateway, with a stand-in for the Enterprise validator. An
// endpoint that names no issuers accepts it as the agent its SPIFFE ID is
// bound to; one that names its issuers refuses it, and the request does not
// reach the vendor. Plugin endpoints: internal/api,
// token_auth_workload_test.go.
package integration

import (
	"context"
	"fmt"
	"net/http"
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

const workloadID = "spiffe://example.org/bot"

// workloadValidator accepts any credential as workloadID's JWT-SVID.
type workloadValidator struct{}

func (workloadValidator) Update(tokenauth.Config) {}

func (workloadValidator) Validate(context.Context, string, []uint) (*tokenauth.Result, error) {
	return &tokenauth.Result{TrustDomainID: 3, SPIFFEID: workloadID, Actor: workloadID, Identity: &authidentity.IdentityContext{
		CredentialType: authidentity.CredentialSVIDJWT,
		Actor:          &authidentity.Principal{Issuer: "spiffe://example.org", ID: workloadID, Verification: authidentity.VerificationVerified},
	}}, nil
}

func TestEdge_WorkloadIdentityOnLLMRoutes(t *testing.T) {
	tokenauth.Register(func() tokenauth.Validator { return workloadValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	var db *gorm.DB
	sync := func(snap *pb.ConfigurationSnapshot) {
		snap.Version, snap.SnapshotTime = fmt.Sprint(time.Now().UnixNano()), timestamppb.Now()
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snap))
	}
	baseURL, backend := setupTrafficTestContainer(t, func(*config.Config) {}, func(c *services.ServiceContainer, d *gorm.DB, llm *mgwdb.LLM, _ *mgwdb.App) {
		db = d
		store, err := services.NewTokenBindingStore(d)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{
			Bindings: []*pb.SPIFFEBinding{{SpiffeId: workloadID, AppId: 21}}}})
		c.TokenBindings = store
		created := timestamppb.New(time.Now().Add(-time.Hour))
		endpoint := func(id uint32, slug string, issuers ...uint32) *pb.LLMConfig {
			return &pb.LLMConfig{Id: id, Name: slug, Slug: slug, Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created,
				TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true, IssuerIds: issuers}}
		}
		sync(&pb.ConfigurationSnapshot{
			Llms: []*pb.LLMConfig{endpoint(11, "open"), endpoint(12, "restricted", 7)},
			Apps: []*pb.AppConfig{{Id: 21, Name: "bot", IsActive: true, LlmIds: []uint32{11, 12}, CreatedAt: created, UpdatedAt: created}},
			AgentApps: []*pb.AgentAppConfig{{AppId: 21, Status: models.AgentStatusActive,
				Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: workloadID}}}},
		})
	})
	t.Cleanup(func() { sync(&pb.ConfigurationSnapshot{}) })

	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`
	for _, route := range []string{"/llm/call/%s/v1/chat/completions", "/llm/rest/%s/v1/chat/completions", "/ai/%s/v1/chat/completions"} {
		status, body := gatewayPost(t, baseURL+fmt.Sprintf(route, "open"), "svid", chat)
		assert.Equal(t, http.StatusOK, status, "%s names no issuers: %s", route, body)

		before := backend.GetRequestCount()
		status, body = gatewayPost(t, baseURL+fmt.Sprintf(route, "restricted"), "svid", chat)
		assert.Equal(t, http.StatusUnauthorized, status, "%s names its issuers: %s", route, body)
		assert.Contains(t, string(body), authidentity.ErrInvalidToken, route)
		assert.Equal(t, before, backend.GetRequestCount(), "%s: not sent to the vendor", route)
	}
}
