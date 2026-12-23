package plugins

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/TykTechnologies/midsommar/v2/pkg/pluginenv"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// sessionStub is a plugin whose OpenSession blocks until its context ends,
// or, with release set, until the test releases it whatever its context does.
type sessionStub struct {
	pb.PluginServiceClient
	opened  chan struct{} // one value per OpenSession call
	release chan struct{}
}

func (s *sessionStub) OpenSession(ctx context.Context, _ *pb.OpenSessionRequest, _ ...grpc.CallOption) (*pb.OpenSessionResponse, error) {
	s.opened <- struct{}{}
	if s.release != nil {
		<-s.release
		return nil, context.Canceled
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *sessionStub) CloseSession(context.Context, *pb.CloseSessionRequest, ...grpc.CallOption) (*pb.CloseSessionResponse, error) {
	return &pb.CloseSessionResponse{}, nil
}

func (s *sessionStub) Shutdown(context.Context, *pb.ShutdownRequest, ...grpc.CallOption) (*pb.ShutdownResponse, error) {
	return &pb.ShutdownResponse{}, nil
}

// storePlugin registers plugin 1 and its session as loadPlugin does, and
// returns the function loadPlugin runs as the loop's goroutine.
func storePlugin(pm *PluginManager, stub *sessionStub) (*pluginSession, func()) {
	client := &MicrogatewayPluginClient{pluginStub: stub}
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.loadedPlugins[1] = &LoadedPlugin{ID: 1, Name: "p", GRPCClient: client}
	session := pm.addPluginSession(1)
	return session, func() { pm.runPluginSessionLoop(session, 1, client, 0) }
}

func currentSession(pm *PluginManager) *pluginSession {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.pluginSessions[1]
}

func ended(s *pluginSession) bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func receive(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatal(what)
	}
}

// An unload that comes before the session loop's goroutine has run still ends
// it. The loop used to register itself when it ran, so this unload found
// nothing to cancel and the loop called the stopped plugin every five seconds
// until the gateway restarted.
func TestUnloadPlugin_BeforeTheSessionLoopRuns(t *testing.T) {
	pm := NewPluginManager(&mockPluginService{})
	stub := &sessionStub{opened: make(chan struct{}, 8)}
	session, loop := storePlugin(pm, stub)

	unloaded := make(chan error, 1)
	go func() { unloaded <- pm.UnloadPlugin(1) }()
	receive(t, session.ctx.Done(), "the unload did not cancel the session")

	go loop()
	receive(t, session.done, "the session loop is still running")
	require.NoError(t, <-unloaded)
	assert.Empty(t, stub.opened, "the unloaded plugin was not called")
	assert.Nil(t, currentSession(pm))
}

// The old loop of a reloaded plugin may end after the new one has started. It
// leaves the new one's entry alone, so the next unload still ends that loop.
func TestReloadPlugin_OldSessionLoopEndsAfterTheNewOneStarted(t *testing.T) {
	saved := sessionStopTimeout
	sessionStopTimeout = time.Millisecond
	t.Cleanup(func() { sessionStopTimeout = saved })
	logs := captureLogs(t)

	pm := NewPluginManager(&mockPluginService{})
	stuck := &sessionStub{opened: make(chan struct{}, 8), release: make(chan struct{})}
	oldSession, oldLoop := storePlugin(pm, stuck)
	go oldLoop()
	receive(t, stuck.opened, "the old loop opened no session")

	// The old loop does not end in time: the unload says so once and goes on.
	require.NoError(t, pm.UnloadPlugin(1))
	require.False(t, ended(oldSession))
	assert.Equal(t, 1, strings.Count(logs.String(), "session loop has not ended yet"))

	stub := &sessionStub{opened: make(chan struct{}, 8)}
	newSession, newLoop := storePlugin(pm, stub)
	go newLoop()
	receive(t, stub.opened, "the new loop opened no session")

	close(stuck.release)
	receive(t, oldSession.done, "the old loop did not end")
	require.Same(t, newSession, currentSession(pm), "the old loop removed the new loop's entry")

	sessionStopTimeout = 30 * time.Second
	require.NoError(t, pm.UnloadPlugin(1))
	assert.True(t, ended(newSession), "the unload ended the new loop")
	assert.Nil(t, currentSession(pm))
}

// With a real plugin process: the session is registered when LoadPlugin
// returns, and its loop has ended when UnloadPlugin returns. This plugin has no
// OpenSession, so its loop is mostly in the delay before the next try.
func TestLoadPlugin_UnloadLeavesNoSessionLoop(t *testing.T) {
	self, err := os.Executable()
	require.NoError(t, err)
	t.Setenv(msgSizeHelperEnv, "gatewayplugin_sdk")
	t.Setenv("PLUGIN_RUNTIME", "gateway")
	t.Setenv(pluginenv.EnvPassthrough, msgSizeHelperEnv+",PLUGIN_RUNTIME")
	t.Setenv("MICROGATEWAY_ALLOW_ALL_PLUGIN_PATHS", "1")

	p := PluginData{ID: 1, Name: "p", HookType: "post_auth", Command: self, IsActive: true}
	pm := NewPluginManager(&mockPluginService{getPluginByID: map[uint]PluginData{1: p}})
	_, err = pm.LoadPlugin(1)
	require.NoError(t, err)
	session := currentSession(pm)
	require.NotNil(t, session, "registered before the loop's goroutine starts")

	stopped, err := pm.stopPlugin(1)
	require.NoError(t, err)
	require.Same(t, session, stopped)
	began := time.Now()
	require.True(t, session.wait(30*time.Second), "the session loop is still running")
	t.Logf("the loop ended %s after the plugin was stopped", time.Since(began))
}
