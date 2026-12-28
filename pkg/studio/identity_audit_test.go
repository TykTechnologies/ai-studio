//go:build !enterprise

package studio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	grpclib "google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// auditSink is an audit trail in memory, in place of the Enterprise one.
type auditSink struct {
	audit.Service
	conf   config.AuditConfig
	onStop func()

	mu      sync.Mutex
	records []models.AuditRecord
	stopped bool
	late    int
}

func (a *auditSink) Record(_ context.Context, rec *models.AuditRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		a.late++
	}
	a.records = append(a.records, *rec)
	return nil
}

func (a *auditSink) Stop() {
	if a.onStop != nil {
		a.onStop()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
}

func (a *auditSink) identityRecords() (out []models.AuditRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.records {
		if r.Route == "gateway/identity-denial" {
			out = append(out, r)
		}
	}
	return out
}

// useAuditSink has the next Studio or control plane write to an auditSink.
func useAuditSink(t *testing.T) *auditSink {
	t.Helper()
	require.False(t, audit.IsEnterpriseAvailable())
	sink := &auditSink{Service: audit.NewService(nil, config.AuditConfig{})}
	audit.RegisterEnterpriseFactory(func(_ *gorm.DB, conf config.AuditConfig) audit.Service {
		sink.conf = conf
		return sink
	})
	t.Cleanup(func() { audit.RegisterEnterpriseFactory(nil) })
	return sink
}

// A headless control plane audits the refusals its edges report, never
// applies a retention of its own, and stops the audit trail after the
// streams (TAS-119).
func TestControlPlaneAuditsIdentityDenials_Postgres(t *testing.T) {
	db := migratedSchema(t)
	owner := &models.User{Email: "owner@example.com", Name: "Owner"}
	require.NoError(t, db.Create(owner).Error)
	app := &models.App{Name: "Billing bot", UserID: owner.ID}
	require.NoError(t, app.Create(db))

	sink := useAuditSink(t)
	opts := headlessOptions(t, db)
	opts.Config.Audit.Enabled = true
	opts.Config.Audit.RetentionDays = 7
	c, err := NewControlPlane(opts)
	require.NoError(t, err)
	stop := sync.OnceFunc(func() { stopControlPlane(t, c) })
	t.Cleanup(stop)
	assert.Zero(t, sink.conf.RetentionDays, "only the full Studio deletes records")
	assert.True(t, sink.conf.Enabled)

	lis, err := listenLocal()
	require.NoError(t, err)
	go func() { _ = c.Serve(lis) }()
	conn, err := grpclib.NewClient(lis.Addr().String(), grpclib.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	client := pb.NewConfigurationSyncServiceClient(conn)
	const edgeID = "edge-on-headless"
	reg, err := client.RegisterEdge(edgeContext(context.Background()), &pb.EdgeRegistrationRequest{EdgeId: edgeID, Version: "test"})
	require.NoError(t, err)
	require.True(t, reg.Success, reg.Message)
	edge := openEdgeStream(t, client, edgeID)

	payload, err := json.Marshal(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: app.ID})
	require.NoError(t, err)
	require.NoError(t, edge.st.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Event{Event: &pb.EventFrame{
		Id: "denial-1", Topic: eventbridge.IdentityDenialTopic, Origin: "someone-else", Dir: int32(eventbridge.DirUp), Payload: payload,
	}}}))
	require.Eventually(t, func() bool { return len(sink.identityRecords()) == 1 }, 10*time.Second, 10*time.Millisecond)
	rec := sink.identityRecords()[0]
	assert.Equal(t, "Billing bot", rec.ResourceName)
	assert.Contains(t, rec.Error, authidentity.ErrDelegationDepthExceeded)
	assert.Contains(t, rec.Diff, edgeID, "the edge is the connection's")
	assert.NotContains(t, rec.Diff, "someone-else")

	stop()
	assert.True(t, sink.stopped)
	assert.Zero(t, sink.late, "nothing is recorded after the audit trail stopped")
}

// Studio's audit trail stops after what still reports to it.
func TestStudioStopsTheAuditTrailLast(t *testing.T) {
	sink := useAuditSink(t)
	s, err := New(newTestOptions(t))
	require.NoError(t, err)
	require.NotNil(t, s.identityDenials)
	stops := 0
	sink.onStop = func() {
		stops++
		// A closed reporter counts a denial as dropped at once.
		before := s.identityDenials.Dropped()
		s.identityDenials.Report(identityaudit.Denial{Code: authidentity.ErrDelegationDepthExceeded, AppID: 1})
		assert.Equal(t, before+1, s.identityDenials.Dropped(), "the gateway's refusals are recorded first")
	}
	stopStudio(t, s)
	assert.Equal(t, 1, stops)
	assert.Zero(t, sink.late)
}

// A request Studio's own gateway refuses for its identity is in the audit
// trail (TAS-119).
func TestStudioGatewayAuditsIdentityDenials(t *testing.T) {
	sink := useAuditSink(t)
	opts := newTestOptions(t)
	s, err := New(opts)
	require.NoError(t, err)
	t.Cleanup(func() { stopStudio(t, s) })
	llm := &models.LLM{Name: "Guarded", Vendor: models.OPENAI, Active: true, APIEndpoint: "http://127.0.0.1:1", APIKey: "k", DefaultModel: "gpt-4o", AllowInternalHost: true,
		IdentityRequirements: models.IdentityRequirements{MinAssurance: string(authidentity.AssuranceJWT)}}
	require.NoError(t, opts.DB.Create(llm).Error)
	user, err := s.service.CreateUser(services.UserDTO{Email: "denied@example.com", Name: "d", Password: "password123"})
	require.NoError(t, err)
	agent, err := s.service.CreateApp("Coder", "", user.ID, nil, []uint{llm.ID}, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	member, err := s.service.CreateApp("Member", "", user.ID, nil, []uint{llm.ID}, nil, nil, nil, nil)
	require.NoError(t, err)
	// Only a membership makes such an App, and projects are Enterprise.
	require.NoError(t, opts.DB.Model(&models.App{}).Where("id = ?", member.ID).UpdateColumn("kind", models.AppKindProjectMember).Error)
	shared, err := s.service.CreateApp("Shared", "", user.ID, nil, []uint{llm.ID}, nil, nil, nil, nil)
	require.NoError(t, err)
	for _, a := range []*models.App{agent, member, shared} {
		require.NoError(t, agentkey.Approve(s.service, a.ID))
	}
	require.NoError(t, s.proxy.Reload())

	// denied sends a request with the App's key and returns its record.
	denied := func(id uint) models.AuditRecord {
		t.Helper()
		app, err := s.service.GetAppByID(id)
		require.NoError(t, err)
		before := len(sink.identityRecords())
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/guarded/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+app.Credential.Secret)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ProxyHandler().ServeHTTP(w, r)
		require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
		require.Eventually(t, func() bool { return len(sink.identityRecords()) == before+1 }, 10*time.Second, 10*time.Millisecond)
		rec := sink.identityRecords()[before]
		assert.Contains(t, rec.Error, authidentity.ErrInsufficientIdentityAssurance)
		assert.Equal(t, "Guarded", rec.ResourceName)
		assert.Contains(t, rec.Diff, `"`+app.Name+`"`)
		assert.NotContains(t, rec.Diff, "edge_id")
		return rec
	}
	actor := func(r models.AuditRecord) []string {
		return []string{r.ActorType, r.UserName, r.ActorVerification, r.OnBehalfOf, r.SubjectVerification}
	}

	// Whose key it was (rule R7): the agent, by name, or the member. Any
	// other App's key is shared and names nobody.
	rec := denied(agent.ID)
	assert.Equal(t, []string{models.AuditActorAgent, "Coder", "verified", "", "none"}, actor(rec))
	assert.Contains(t, rec.Diff, "agent_id")
	assert.Zero(t, rec.UserID, "not the user who made the agent")
	rec = denied(member.ID)
	assert.Equal(t, []string{models.AuditActorUser, "d", "verified", "", "none"}, actor(rec))
	assert.Equal(t, user.ID, rec.UserID)
	assert.NotContains(t, rec.Diff, "agent_id")
	rec = denied(shared.ID)
	assert.Equal(t, []string{"", "", "none", "", "none"}, actor(rec))
	assert.Zero(t, rec.UserID)
}
