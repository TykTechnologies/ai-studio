package grpc

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// LookupVCSReports answers only for an App, user and session that have a report and
// whose App the edge's namespace serves. Everything else gives the same answer: none.
func TestControlServer_LookupVCSReports(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	// team-a takes the one namespace slot, team-b has none.
	for id, ns := range map[string]string{"edge-a": "team-a", "edge-d": "default"} {
		_, err := server.RegisterEdge(edgeCtx(ns), &pb.EdgeRegistrationRequest{EdgeId: id, EdgeNamespace: ns, Version: "1.0.0"})
		require.NoError(t, err)
	}
	app := func(name, namespace string, active bool) uint32 {
		a := &models.App{Name: name, UserID: 1, IsActive: true, Namespace: namespace}
		require.NoError(t, db.Create(a).Error)
		require.NoError(t, db.Model(a).Update("is_active", active).Error)
		return uint32(a.ID)
	}
	team, global, elsewhere := app("team", "team-a", true), app("global", "", true), app("elsewhere", "team-b", true)
	inactive, deleted := app("inactive", "team-a", false), app("deleted", "team-a", true)
	require.NoError(t, db.Delete(&models.App{}, deleted).Error)
	now := time.Now()
	report := func(app uint32, user uint, session string, at time.Time) {
		require.NoError(t, models.SaveVCSReport(db, models.VCSReport{AppID: uint(app), UserID: user, SessionID: session, Type: "git",
			Repository: fmt.Sprintf("https://github.com/acme/app-%d-user-%d", app, user), Revision: "a1"}, at))
	}
	session := func(app, user uint32, id string) *pb.VCSReportSession {
		return &pb.VCSReportSession{AppId: app, UserId: user, SessionId: id}
	}
	lookup := func(ns, edge string, sessions ...*pb.VCSReportSession) []string {
		t.Helper()
		resp, err := server.LookupVCSReports(edgeCtx(ns), &pb.VCSReportsRequest{EdgeId: edge, EdgeNamespace: ns, Sessions: sessions})
		require.NoError(t, err)
		out := []string{}
		for _, r := range resp.Reports {
			out = append(out, fmt.Sprintf("%d %s %s %s", r.Session, r.Type, r.Repository, r.Revision))
		}
		return out
	}

	assert.Empty(t, lookup("team-a", "edge-a", session(team, 2, "s")), "no reports at all")
	server.vcsReports = models.VCSReportsSeen{} // it would look again in 5 seconds
	for _, a := range []uint32{team, global, elsewhere, inactive, deleted} {
		report(a, 2, "s", now)
	}
	report(team, 3, "s", now)
	report(team, 2, "expired", now.Add(-models.VCSReportLife-time.Hour))

	assert.Equal(t, []string{
		fmt.Sprintf("1 git https://github.com/acme/app-%d-user-2 a1", team),
		fmt.Sprintf("2 git https://github.com/acme/app-%d-user-3 a1", team),
		fmt.Sprintf("3 git https://github.com/acme/app-%d-user-2 a1", global),
	}, lookup("team-a", "edge-a", session(team, 2, "unknown"), session(team, 2, "s"), session(team, 3, "s"), session(global, 2, "s")))

	for name, s := range map[string]*pb.VCSReportSession{
		"no report": session(team, 2, "unknown"), "another user's": session(team, 4, "s"), "expired": session(team, 2, "expired"),
		"another namespace": session(elsewhere, 2, "s"), "inactive App": session(inactive, 2, "s"), "deleted App": session(deleted, 2, "s"),
		"no such App": session(99999, 2, "s"), "no user": session(team, 0, "s"), "no session": session(team, 2, ""),
		"not a session id": session(team, 2, strings.Repeat("s", 300)), "nil": nil,
	} {
		assert.Empty(t, lookup("team-a", "edge-a", s), name)
		assert.Len(t, lookup("team-a", "edge-a", s, session(team, 2, "s")), 1, "%s: the others are answered", name)
	}
	assert.Len(t, lookup("default", "edge-d", session(team, 2, "s"), session(global, 2, "s")), 1, "the default namespace has the global Apps only")
	assert.Empty(t, lookup("team-b", "", session(elsewhere, 2, "s")), "an unlicensed namespace")
	assert.Empty(t, lookup("team-a", "edge-a"), "nothing asked")

	// The namespace is the credential's.
	for name, req := range map[string]*pb.VCSReportsRequest{
		"another namespace":             {EdgeId: "edge-a", EdgeNamespace: "team-b"},
		"another namespace's edge's id": {EdgeId: "edge-d", EdgeNamespace: "team-a"},
	} {
		req.Sessions = []*pb.VCSReportSession{session(team, 2, "s")}
		_, err := server.LookupVCSReports(edgeCtx("team-a"), req)
		assert.Equal(t, codes.PermissionDenied, status.Code(err), name)
	}
	_, err := server.LookupVCSReports(t.Context(), &pb.VCSReportsRequest{})
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
	_, err = server.LookupVCSReports(edgeCtx("team-a"), &pb.VCSReportsRequest{EdgeId: "edge-a", Sessions: make([]*pb.VCSReportSession, maxVCSReportSessions+1)})
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// A fault is not "none".
	require.NoError(t, db.Migrator().DropTable(&models.VCSReport{}))
	_, err = server.LookupVCSReports(edgeCtx("team-a"), &pb.VCSReportsRequest{EdgeId: "edge-a", Sessions: []*pb.VCSReportSession{session(team, 2, "s")}})
	assert.Equal(t, codes.Unavailable, status.Code(err))
}
