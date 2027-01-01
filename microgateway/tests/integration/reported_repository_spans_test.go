// tests/integration/reported_repository_spans_test.go
//
// TAS-114: the Microgateway asks Studio which repository was reported for a session,
// for the call's exported span. A Studio that does not answer, or is too old for the
// question, costs the call no time and the span only the repository.
// tests/projectse2e has the same with a real Studio.
package integration

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/tests/spancollector"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// reportSource asks a Studio; ended gets the result of each question.
type reportSource struct {
	lookup func(context.Context, *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error)
	asked  chan struct{}
	ended  chan error
}

func (s *reportSource) AddStreamReadyHook(func()) {}

func (s *reportSource) LookupVCSReports(ctx context.Context, req *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error) {
	s.asked <- struct{}{}
	resp, err := s.lookup(ctx, req)
	s.ended <- err
	return resp, err
}

func TestEdge_ReportedRepositoryNeverHoldsACall(t *testing.T) {
	// An older Studio: a control server that does not know the call.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	old := grpc.NewServer()
	older := pb.ConfigurationSyncService_ServiceDesc
	older.Methods = nil
	for _, m := range pb.ConfigurationSyncService_ServiceDesc.Methods {
		if m.MethodName != "LookupVCSReports" {
			older.Methods = append(older.Methods, m)
		}
	}
	old.RegisterService(&older, pb.UnimplementedConfigurationSyncServiceServer{})
	go func() { _ = old.Serve(ln) }()
	t.Cleanup(old.Stop)
	conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	for name, c := range map[string]struct {
		lookup func(context.Context, *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error)
		code   codes.Code
	}{
		"hangs": {func(ctx context.Context, _ *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error) {
			<-ctx.Done()
			return nil, status.FromContextError(ctx.Err()).Err()
		}, codes.DeadlineExceeded},
		"older": {func(ctx context.Context, req *pb.VCSReportsRequest) (*pb.VCSReportsResponse, error) {
			return pb.NewConfigurationSyncServiceClient(conn).LookupVCSReports(ctx, req)
		}, codes.Unimplemented},
	} {
		t.Run(name, func(t *testing.T) {
			collector := spancollector.Start(t)
			src := &reportSource{lookup: c.lookup, asked: make(chan struct{}, 10), ended: make(chan error, 10)}
			token := fmt.Sprintf("mcpat_%064x", time.Now().UnixNano())
			baseURL, _ := setupTrafficTestContainer(t, func(*config.Config) {}, func(sc *services.ServiceContainer, d *gorm.DB, _ *mgwdb.LLM, app *mgwdb.App) {
				sc.ReportedRepositories = services.NewReportedRepositories(src)
				clientID := models.SignInClientID(models.AgentTypeClaudeCode)
				require.NoError(t, d.Model(app).Update("user_id", signInUserID).Error)
				require.NoError(t, d.Create(&mgwdb.OAuthClientEdge{ClientID: clientID, ClientSecret: "x", ClientName: "Claude Code", UserID: signInUserID, Scope: "llm"}).Error)
				require.NoError(t, d.Create(&mgwdb.AccessTokenEdge{TokenHash: edgeTokenHash(token), TokenEncrypted: "x", ClientID: clientID,
					UserID: signInUserID, AppID: app.ID, Scope: "llm", ExpiresAt: time.Now().Add(time.Hour),
					SignIn: mgwdb.SignInBindingEdge{AgentType: models.AgentTypeClaudeCode}}).Error)
			})
			call := func(trace string) {
				t.Helper()
				req, err := http.NewRequest(http.MethodPost, baseURL+"/llm/call/mock-openai/v1/chat/completions",
					strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hi"}]}`))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Traceparent", "00-"+trace+"-00000000000000a1-01")
				req.Header.Set(authidentity.HeaderSessionID, "session")
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
				for k := range spancollector.Attributes(collector.Calls(t, trace, 1)[0]) {
					assert.False(t, strings.HasPrefix(k, "vcs."), k)
				}
			}
			call(fmt.Sprintf("%032x", 1))
			<-src.asked
			if name == "hangs" {
				assert.Empty(t, src.ended, "the call was served and its span exported while the question was open")
			}
			assert.Equal(t, c.code, status.Code(<-src.ended))
			for i := range 3 {
				call(fmt.Sprintf("%032x", 2+i))
			}
			assert.Empty(t, src.asked, "not asked again for every call")
		})
	}
}
