package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/chat_session"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// stubAgentPlugin answers HandleAgentMessage with an error and counts the
// calls: a call means the request got past the session checks.
type stubAgentPlugin struct {
	pb.PluginServiceClient
	calls atomic.Int32
}

func (s *stubAgentPlugin) HandleAgentMessage(context.Context, *pb.AgentMessageRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[pb.AgentMessageChunk], error) {
	s.calls.Add(1)
	return nil, errors.New("stub agent plugin")
}

type agentOwnerFixture struct {
	owner, other  *models.User
	agent, agent2 *models.AgentConfig
	plugin        *stubAgentPlugin
	queues        chan string
	router        func(*models.User) *gin.Engine
}

func newAgentOwnerFixture(t *testing.T) *agentOwnerFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	config := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	a := NewAPI(service, true, authService, config, nil, emptyFile, nil)

	owner := &models.User{Email: "agent-owner@test.com", Name: "Owner", EmailVerified: true}
	require.NoError(t, owner.Create(db))
	other := &models.User{Email: "agent-other@test.com", Name: "Other", EmailVerified: true}
	require.NoError(t, other.Create(db))

	plugin := &models.Plugin{Name: "stub agent", Command: "grpc://127.0.0.1:1", HookType: models.HookTypeAgent, IsActive: true}
	require.NoError(t, db.Create(plugin).Error)
	app := &models.App{Name: "agent app", UserID: owner.ID}
	require.NoError(t, db.Create(app).Error)
	mk := func(slug string) *models.AgentConfig {
		ag := &models.AgentConfig{Name: slug, Slug: slug, PluginID: plugin.ID, AppID: app.ID, IsActive: true}
		require.NoError(t, db.Create(ag).Error)
		return ag
	}

	queues := make(chan string, 16)
	createAgentQueue = func(_ *API, name string) (chat_session.MessageQueue, error) {
		queues <- name
		return chat_session.NewDefaultQueueFactory(0).CreateQueue(name, nil)
	}
	stub := &stubAgentPlugin{}
	agentPluginClient = func(*API, uint) (pb.PluginServiceClient, error) { return stub, nil }
	t.Cleanup(func() {
		agentPluginClient = func(a *API, id uint) (pb.PluginServiceClient, error) { return a.service.GetPluginClient(id) }
		createAgentQueue = func(a *API, name string) (chat_session.MessageQueue, error) {
			return chat_session.CreateDefaultQueueFactoryWithSharedDB(a.service.DB).CreateQueue(name, nil)
		}
	})

	return &agentOwnerFixture{
		owner: owner, other: other, agent: mk("agent-one"), agent2: mk("agent-two"), plugin: stub, queues: queues,
		router: func(u *models.User) *gin.Engine {
			r := gin.New()
			g := r.Group("/common")
			g.Use(func(c *gin.Context) { c.Set("user", u); c.Next() })
			g.GET("/agents/:id/stream", a.HandleAgentSSE)
			g.POST("/agents/:id/message", a.HandleAgentMessage)
			a.SetupAgentV2Routes(g)
			return r
		},
	}
}

// openStream opens the v1 agent stream as u, passing clientSessionID, and
// returns the session ID the server announced; the stream stays open until
// the test ends.
func (f *agentOwnerFixture) openStream(t *testing.T, u *models.User, clientSessionID string) string {
	t.Helper()
	srv := httptest.NewServer(f.router(u))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })
	url := fmt.Sprintf("%s/common/agents/%d/stream", srv.URL, f.agent.ID)
	if clientSessionID != "" {
		url += "?session_id=" + clientSessionID
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	sc := bufio.NewScanner(resp.Body)
	deadline := time.Now().Add(5 * time.Second)
	for sc.Scan() && time.Now().Before(deadline) {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var msg struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &msg) == nil && msg.SessionID != "" {
			// The session is stored just after the event is flushed.
			require.Eventually(t, func() bool { _, ok := agentSessions.Load(msg.SessionID); return ok }, 2*time.Second, 10*time.Millisecond)
			return msg.SessionID
		}
	}
	t.Fatal("no session event on the agent stream")
	return ""
}

// v1: the queue (and session) ID is a fresh random one, whatever the client
// asks for, so a second user naming the first user's session gets a queue of
// their own; messages to a session need its owner and its agent.
func TestAgentV1_SessionBoundToOwnerAndAgent(t *testing.T) {
	f := newAgentOwnerFixture(t)

	predictable := fmt.Sprintf("agent-%d-%d", f.agent.ID, f.owner.ID)
	ownerSession := f.openStream(t, f.owner, predictable)
	ownerQueue := <-f.queues
	assert.Equal(t, ownerSession, ownerQueue, "the queue is named after the session")
	assert.NotEqual(t, predictable, ownerQueue, "the client's session_id does not name the queue")
	otherSession := f.openStream(t, f.other, ownerSession)
	otherQueue := <-f.queues
	assert.NotEqual(t, ownerQueue, otherQueue, "another user naming the session gets a queue of their own")
	assert.Equal(t, otherSession, otherQueue)

	msg := map[string]any{"message": "hi"}
	w := apitest.PerformRequest(f.router(f.other), "POST", fmt.Sprintf("/common/agents/%d/message?session_id=%s", f.agent.ID, ownerSession), msg)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/agents/%d/message?session_id=%s", f.agent2.ID, ownerSession), msg)
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Zero(t, f.plugin.calls.Load(), "refused messages never reach the plugin")

	w = apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/agents/%d/message?session_id=%s", f.agent.ID, ownerSession), msg)
	assert.Equal(t, int32(1), f.plugin.calls.Load(), "the owner's message reaches the plugin: %d %s", w.Code, w.Body.String())
}

// v2: resuming a session through another agent's path is not found, and
// another user's session is refused.
func TestAgentV2_ResumeChecksOwnerAndAgent(t *testing.T) {
	f := newAgentOwnerFixture(t)
	w := apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/agents/%d/sessions", f.agent.ID), map[string]any{})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var sess V2SessionResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &sess))
	t.Cleanup(func() { getChatHub().Remove(sess.SessionID) })

	w = apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/agents/%d/sessions", f.agent2.ID), map[string]any{"session_id": sess.SessionID})
	assert.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = apitest.PerformRequest(f.router(f.other), "POST", fmt.Sprintf("/common/agents/%d/sessions", f.agent.ID), map[string]any{"session_id": sess.SessionID})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = apitest.PerformRequest(f.router(f.other), "POST", fmt.Sprintf("/common/agent-sessions/%s/runs", sess.SessionID), map[string]any{"message": "hi"})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	w = apitest.PerformRequest(f.router(f.owner), "POST", fmt.Sprintf("/common/agents/%d/sessions", f.agent.ID), map[string]any{"session_id": sess.SessionID})
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
