package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// linkUser links subject of issuer to a new user, under the issuer's key
// unless key is given.
func linkUser(t *testing.T, db *gorm.DB, issuer *models.TokenIssuer, email, subject string, key ...string) *models.User {
	t.Helper()
	u := &models.User{Email: email, Name: email}
	require.NoError(t, db.Create(u).Error)
	k := issuer.LinkKey()
	if len(key) > 0 {
		k = key[0]
	}
	require.NoError(t, db.Create(&models.UserExternalIdentity{UserID: u.ID, IssuerID: issuer.ID, Subject: subject,
		Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: k}).Error)
	return u
}

// memberApp gives the user a project member App in namespace.
func memberApp(t *testing.T, db *gorm.DB, u *models.User, namespace string) *models.App {
	t.Helper()
	a := &models.App{Name: "member " + u.Email, UserID: u.ID, Namespace: namespace, IsActive: true, ManagedByProject: true}
	require.NoError(t, db.Create(a).Error)
	return a
}

// TAS-84 znqr.27: the links a namespace's edges get are those of the users
// who are not service accounts, a disabled one's marked (znqr.427), under an enabled issuer's current key, each saying
// whether the user has a project member App the namespace may serve (the
// user's own access by token needs one; an agent acting for the user does
// not, znqr.25) and carrying the user's entitlements.
func TestTokenUserLinksOfANamespace(t *testing.T) {
	db := setupTestDB(t)
	issuer := bindingIssuer(t, db)
	off := &models.TokenIssuer{ID: 2, Name: "Off", Slug: "off", IssuerURL: "https://off.example.com", Enabled: true}
	require.NoError(t, db.Create(off).Error)

	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	require.NoError(t, db.Model(alice).UpdateColumn("default_project_id", 7).Error)
	memberApp(t, db, alice, "")
	linkUser(t, db, issuer, "bob@example.test", "00u-bob") // no member App
	carol := linkUser(t, db, issuer, "carol@example.test", "00u-carol")
	memberApp(t, db, carol, "eu")
	dave := linkUser(t, db, issuer, "dave@example.test", "00u-dave")
	memberApp(t, db, dave, "")
	require.NoError(t, db.Model(dave).UpdateColumn("disabled", true).Error)
	bot := linkUser(t, db, issuer, "bot@example.test", "00u-bot")
	memberApp(t, db, bot, "")
	require.NoError(t, db.Model(bot).UpdateColumn("account_type", models.AccountTypeService).Error)
	erin := linkUser(t, db, issuer, "erin@example.test", "00u-erin", "another-key")
	memberApp(t, db, erin, "")
	frank := linkUser(t, db, off, "frank@example.test", "00u-frank")
	memberApp(t, db, frank, "")
	require.NoError(t, db.Model(off).UpdateColumn("enabled", false).Error)
	gone := linkUser(t, db, issuer, "gone@example.test", "00u-gone")
	deleted := memberApp(t, db, gone, "")
	require.NoError(t, db.Delete(deleted).Error)

	links, err := tokenUserLinks(db, models.DefaultNamespace)
	require.NoError(t, err)
	aliceEnts, err := services.UserDelegationEntitlements(db, alice.ID)
	require.NoError(t, err)
	member := map[string]bool{}
	var subjects []string
	for _, l := range links {
		subjects = append(subjects, l.Subject)
		member[l.Subject] = l.HasMemberApp
	}
	assert.Equal(t, []string{"00u-alice", "00u-bob", "00u-carol", "00u-dave", "00u-gone"}, subjects,
		"not the service account, a link under another key, or one of a disabled issuer")
	assert.Equal(t, map[string]bool{"00u-alice": true, "00u-bob": false, "00u-carol": false, "00u-dave": false, "00u-gone": false}, member,
		"carol's member App is another namespace's; gone's is deleted")
	assert.Equal(t, &pb.TokenUserLink{IssuerId: 1, IssuerKey: issuer.LinkKey(), Subject: "00u-alice", UserId: uint32(alice.ID),
		DefaultProjectId: 7, HasMemberApp: true, Entitlements: tokenbinding.EntitlementsPB(aliceEnts)}, links[0])
	assert.Equal(t, &pb.TokenUserLink{IssuerId: 1, IssuerKey: issuer.LinkKey(), Subject: "00u-dave", UserId: uint32(dave.ID), Disabled: true}, links[3],
		"the disabled user's link says so and nothing else")

	links, err = tokenUserLinks(db, "eu")
	require.NoError(t, err)
	member = map[string]bool{}
	for _, l := range links {
		member[l.Subject] = l.HasMemberApp
	}
	assert.True(t, member["00u-alice"], "a global member App serves every namespace")
	assert.True(t, member["00u-carol"])
	assert.False(t, member["00u-bob"])
}

// The links travel on the token binding stream: whole in every full table,
// in a delta only when they changed, and their hash on every heartbeat. A
// user who joins a project (a member App created) has it reach the edge
// within the push, as does an unlink.
func TestTokenUserLinksOnTheTokenBindingStream(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)
	issuer := bindingIssuer(t, db)
	svc := services.NewService(db)
	svc.SystemEvents = services.NewSystemEventEmitter(server.eventBus, "hub")

	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	memberApp(t, db, alice, "")
	bob := linkUser(t, db, issuer, "bob@example.test", "00u-bob")

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 1 }, 5*time.Second, 10*time.Millisecond)
	first := tokenBindingMessages(stream)[0]
	assert.True(t, first.Full)
	assert.True(t, first.UserLinksSet)
	assert.True(t, first.EntitlementsSet, "the links carry entitlements: an edge must not read them as a legacy hub's")
	require.Len(t, first.UserLinks, 2)
	assert.Equal(t, "00u-alice", first.UserLinks[0].Subject)
	assert.True(t, first.UserLinks[0].HasMemberApp)
	assert.Equal(t, "00u-bob", first.UserLinks[1].Subject)
	assert.False(t, first.UserLinks[1].HasMemberApp)

	heartbeat(stream, "edge-1")
	require.Eventually(t, func() bool {
		for _, m := range stream.sent() {
			if hb := m.GetHeartbeatResponse(); hb != nil {
				return hb.UserLinksHash == tokenbinding.UserLinksHash(first.UserLinks)
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	// Bob joins a project: his member App is created (system.app.created).
	project := &models.Project{Name: "Apollo", BudgetCode: "APOLLO"}
	require.NoError(t, db.Create(project).Error)
	_, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{ProjectID: project.ID, OwnerID: bob.ID, Name: "Apollo: bob"})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		for _, m := range tokenBindingMessages(stream)[1:] {
			if m.UserLinksSet && len(m.UserLinks) == 2 && m.UserLinks[1].HasMemberApp {
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond, "bob's member App reaches the edge within the push")
	msgs := tokenBindingMessages(stream)
	delta := msgs[len(msgs)-1]
	assert.False(t, delta.Full)
	assert.True(t, delta.EntitlementsSet, "a delta's links carry entitlements too")
	assert.Equal(t, first.Hash, delta.Hash, "the binding table is unchanged")

	// Nothing changed: nothing is sent.
	n := len(tokenBindingMessages(stream))
	<-server.pushTokenBindings()
	assert.Len(t, tokenBindingMessages(stream), n)

	// Unlinked: the links go again, without bob's.
	links, err := models.ListUserExternalIdentities(db, bob.ID)
	require.NoError(t, err)
	require.Len(t, links, 1)
	require.NoError(t, svc.UnlinkUserExternalIdentity(bob.ID, links[0].ID))
	require.Eventually(t, func() bool {
		m := tokenBindingMessages(stream)
		last := m[len(m)-1]
		return len(m) > n && last.UserLinksSet && len(last.UserLinks) == 1
	}, 5*time.Second, 20*time.Millisecond, "the unlink reaches the edge within the push")

	// Asked for: the full table carries them.
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_TokenBindingRequest{TokenBindingRequest: &pb.TokenBindingTableRequest{Hash: "stale"}}}
	require.Eventually(t, func() bool {
		m := tokenBindingMessages(stream)
		last := m[len(m)-1]
		return last.Full && last.UserLinksSet && len(last.UserLinks) == 1
	}, 5*time.Second, 10*time.Millisecond)
}

// An unlicensed namespace's edges get no links: no token acts as a user
// there.
func TestTokenUserLinksNotForUnlicensedNamespaces(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	issuer := bindingIssuer(t, db)
	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	memberApp(t, db, alice, "")
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	require.False(t, server.namespaceLicensed("team-b"))

	e, err := server.namespaceTokenState("team-a")
	require.NoError(t, err)
	assert.Len(t, e.links, 1)
	// An agent App bound in team-b: withheld there, with its list's hash.
	agent := &models.App{Name: "agent", IsActive: true, Namespace: "team-b", Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive}
	require.NoError(t, db.Create(agent).Error)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: agent.ID, IssuerID: issuer.ID, TenantID: "t", ClientID: "agent-cli", ApprovalStatus: models.TokenBindingApproved}).Error)
	server.tokenBindingsChanged()
	raw, err := server.readTokenState("team-b")
	require.NoError(t, err)
	require.NotEmpty(t, raw.agentApps, "the namespace has a bound agent App")

	e, err = server.namespaceTokenState("team-b")
	require.NoError(t, err)
	assert.Empty(t, e.links)
	assert.Zero(t, e.linksReadAt, "so an edge uses the empty list, whatever it was answered")
	assert.Equal(t, tokenbinding.UserLinksHash(nil), server.heartbeatTokenState("team-b").linkHash)
	assert.Empty(t, e.agentApps)
	assert.Equal(t, tokenbinding.AgentStatusHash(nil), e.agentAppsHash, "the hash of the list sent, not the withheld one")

	// None are sent, so none are read.
	server.tokenBindingsChanged()
	_, err = server.namespaceTokenState("team-b")
	require.NoError(t, err)
	server.tokenBindingTables.mu.Lock()
	_, read := server.tokenBindingTables.links["team-b"]
	users := server.tokenBindingTables.users
	server.tokenBindingTables.mu.Unlock()
	assert.False(t, read, "an unlicensed namespace's links are not read")
	assert.Nil(t, users, "nor the users' links and entitlements")
}

// TAS-84 znqr.25: the links are global (every namespace's edges see which
// subject is which user), but the entitlements on them name only the
// resources the namespace serves: global ones and its own. An edge is
// never sent another namespace's resource IDs.
func TestTokenUserLinkEntitlementsStayInTheirNamespace(t *testing.T) {
	db := setupTestDB(t)
	issuer := bindingIssuer(t, db)
	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")

	mk := func(v any) { t.Helper(); require.NoError(t, db.Create(v).Error) }
	gLLM, euLLM, usLLM := &models.LLM{Name: "g", Vendor: models.OPENAI}, &models.LLM{Name: "e", Vendor: models.OPENAI, Namespace: "eu"},
		&models.LLM{Name: "u", Vendor: models.OPENAI, Namespace: "us"}
	gDS, euDS := &models.Datasource{Name: "g"}, &models.Datasource{Name: "e", Namespace: "eu"}
	gTool, usTool := &models.Tool{Name: "g"}, &models.Tool{Name: "u", Namespace: "us"}
	euMR := &models.ModelRouter{Name: "e", Slug: "e", Namespace: "eu"}
	usSR := &models.SemanticRouter{Name: "u", Slug: "u", Namespace: "us"}
	for _, v := range []any{gLLM, euLLM, usLLM, gDS, euDS, gTool, usTool, euMR, usSR} {
		mk(v)
	}
	id := func(v uint) uint32 { return uint32(v) }
	everything := &delegation.Entitlements{
		LLMs:            []uint{gLLM.ID, euLLM.ID, usLLM.ID},
		Datasources:     []uint{gDS.ID, euDS.ID},
		Tools:           []uint{gTool.ID, usTool.ID},
		ModelRouters:    []uint{euMR.ID},
		SemanticRouters: []uint{usSR.ID},
	}
	u, err := readUserLinkSources(db)
	require.NoError(t, err)
	require.Len(t, u.rows, 1)
	assert.Equal(t, group_access.IsFilteringEnabled(), u.restricted,
		"narrowed only with group filtering (without it every user is unrestricted and no resource is read)")
	u.ents = map[uint]*delegation.Entitlements{alice.ID: everything} // as Enterprise group filtering would give
	u.restricted = true

	sent := func(ns string) *pb.UserEntitlements {
		t.Helper()
		links, err := namespaceUserLinks(db, ns, u)
		require.NoError(t, err)
		require.Len(t, links, 1, "%s: the link is sent to every namespace", ns)
		return links[0].Entitlements
	}
	eu := sent("eu")
	assert.Equal(t, []uint32{id(gLLM.ID), id(euLLM.ID)}, eu.LlmIds)
	assert.Equal(t, []uint32{id(gDS.ID), id(euDS.ID)}, eu.DatasourceIds)
	assert.Equal(t, []uint32{id(gTool.ID)}, eu.ToolIds)
	assert.Equal(t, []uint32{id(euMR.ID)}, eu.ModelRouterIds)
	assert.Empty(t, eu.SemanticRouterIds, "us's router is not sent to eu")

	us := sent("us")
	assert.Equal(t, []uint32{id(gLLM.ID), id(usLLM.ID)}, us.LlmIds)
	assert.Equal(t, []uint32{id(gDS.ID)}, us.DatasourceIds)
	assert.Equal(t, []uint32{id(gTool.ID), id(usTool.ID)}, us.ToolIds)
	assert.Empty(t, us.ModelRouterIds)
	assert.Equal(t, []uint32{id(usSR.ID)}, us.SemanticRouterIds)

	def := sent(models.DefaultNamespace)
	assert.Equal(t, []uint32{id(gLLM.ID)}, def.LlmIds, "the default namespace: global resources only")
	assert.Equal(t, []uint{gLLM.ID, euLLM.ID, usLLM.ID}, u.ents[alice.ID].LLMs, "the shared sources are not changed")

	u.ents[alice.ID] = delegation.Unrestricted()
	assert.True(t, sent("eu").Unrestricted, "unrestricted stays so")
	u.ents[alice.ID] = nil
	assert.Nil(t, sent("eu"), "none stays none (entitled to nothing)")
}

// The delegation preview's linked flag and the links sent to edges follow
// one eligibility rule (services.EdgeTokenUserLinks): for each reason a
// link is not sent, the preview says the user is not linked, so it never
// promises an agent token an edge refuses (subject_not_provisioned).
func TestPreviewLinkedMatchesEdgeLinks(t *testing.T) {
	cases := []struct {
		name     string
		eligible bool
		setup    func(t *testing.T, db *gorm.DB, issuer *models.TokenIssuer) *models.User
	}{
		{"linked", true, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			return linkUser(t, db, is, "a@example.test", "00u-a")
		}},
		{"no token identity", false, func(t *testing.T, db *gorm.DB, _ *models.TokenIssuer) *models.User {
			u := &models.User{Email: "a@example.test", Name: "a"}
			require.NoError(t, db.Create(u).Error)
			return u
		}},
		{"issuer disabled", false, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			u := linkUser(t, db, is, "a@example.test", "00u-a")
			require.NoError(t, db.Model(is).Update("enabled", false).Error)
			return u
		}},
		{"issuer gone", false, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			u := linkUser(t, db, is, "a@example.test", "00u-a")
			require.NoError(t, db.Unscoped().Delete(is).Error)
			return u
		}},
		{"made under another issuer key", false, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			// As left by a $SECRET/ issuer URL whose value changed behind
			// the reference (an issuer update drops its links itself).
			return linkUser(t, db, is, "a@example.test", "00u-a", "https://old-idp.example.com|sub|")
		}},
		{"only another user linked", false, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			linkUser(t, db, is, "b@example.test", "00u-b")
			u := &models.User{Email: "a@example.test", Name: "a"}
			require.NoError(t, db.Create(u).Error)
			return u
		}},
		{"user disabled", false, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			u := linkUser(t, db, is, "a@example.test", "00u-a")
			require.NoError(t, db.Model(u).Update("disabled", true).Error)
			return u
		}},
		{"service account", false, func(t *testing.T, db *gorm.DB, is *models.TokenIssuer) *models.User {
			u := linkUser(t, db, is, "a@example.test", "00u-a")
			require.NoError(t, db.Model(u).Update("account_type", models.AccountTypeService).Error)
			return u
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := setupTestDB(t)
			issuer := bindingIssuer(t, db)
			u := c.setup(t, db, issuer)
			agent := &models.App{Name: "agent", Kind: models.AppKindAgent}
			require.NoError(t, db.Create(agent).Error)

			src, err := readUserLinkSources(db)
			require.NoError(t, err)
			sent := false
			for _, r := range src.rows {
				sent = sent || (r.UserID == u.ID && !r.Disabled) // a disabled user's is sent as refused
			}
			assert.Equal(t, c.eligible, sent, "sent to edges")
			p, err := services.NewService(db).AppEffectivePermissions(agent, u.ID)
			require.NoError(t, err)
			assert.Equal(t, c.eligible, p.Linked, "the preview")
		})
	}

	// A deleted user is neither sent nor previewed.
	db := setupTestDB(t)
	u := linkUser(t, db, bindingIssuer(t, db), "a@example.test", "00u-a")
	require.NoError(t, db.Delete(u).Error)
	src, err := readUserLinkSources(db)
	require.NoError(t, err)
	assert.Empty(t, src.rows, "a deleted user's link")
	_, err = services.NewService(db).AppEffectivePermissions(&models.App{}, u.ID)
	assert.Error(t, err, "no preview for a deleted user")
}

// The delegation preview narrows the user's entitlements as the edges
// serving the App's namespace narrow the links they are sent
// (services.NamespaceServedResources): an App in x granted y's LLM, which
// the user's group serves, is not effective for it, since x's edges are
// never sent y's IDs. A global App is previewed with the global resources
// only (conservative: it never promises what an edge refuses).
func TestPreviewNarrowedAsTheEdges(t *testing.T) {
	if !group_access.IsFilteringEnabled() {
		t.Skip("group filtering is an Enterprise feature; in CE every user is unrestricted")
	}
	db := setupTestDB(t)
	alice := linkUser(t, db, bindingIssuer(t, db), "alice@example.test", "00u-alice")
	llm := func(name, ns string) *models.LLM {
		l := &models.LLM{Name: name, Vendor: models.OPENAI, Namespace: ns}
		require.NoError(t, db.Create(l).Error)
		return l
	}
	g, x, y := llm("Global", ""), llm("InX", "x"), llm("InY", "y")
	cat := &models.Catalogue{Name: "All", LLMs: []models.LLM{*g, *x, *y}}
	require.NoError(t, db.Create(cat).Error)
	require.NoError(t, db.Create(&models.Group{Name: "Eng", Users: []models.User{*alice}, Catalogues: []models.Catalogue{*cat}}).Error)

	preview := func(namespace string) map[string]bool {
		t.Helper()
		app := &models.App{Name: "agent " + namespace, Kind: models.AppKindAgent, Namespace: namespace, LLMs: []models.LLM{*g, *x, *y}}
		require.NoError(t, db.Create(app).Error)
		p, err := services.NewService(db).AppEffectivePermissions(app, alice.ID)
		require.NoError(t, err)
		require.False(t, p.Unrestricted)
		out := map[string]bool{}
		for _, perm := range p.Permissions {
			out[perm.Name] = perm.Effective
		}
		return out
	}
	assert.Equal(t, map[string]bool{"Global": true, "InX": true, "InY": false}, preview("x"),
		"an App in x: y's LLM is not effective, though alice's group serves it")
	assert.Equal(t, map[string]bool{"Global": true, "InX": false, "InY": false}, preview(""),
		"a global App: the global resources only")

	// The same rule as the links x's edges are sent.
	u, err := readUserLinkSources(db)
	require.NoError(t, err)
	links, err := namespaceUserLinks(db, "x", u)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.ElementsMatch(t, []uint32{uint32(g.ID), uint32(x.ID)}, links[0].Entitlements.LlmIds)
}

// The preview's linked follows the edges: an unlicensed namespace's edges
// are sent no links, so a user is not linked for an App there.
func TestPreviewNotLinkedInUnlicensedNamespace(t *testing.T) {
	server, db, ent := licensedTestServerWith(t, 1)
	t.Cleanup(server.Stop)
	issuer := bindingIssuer(t, db)
	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	admitted, err := ent.AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)
	require.False(t, server.namespaceLicensed("team-b"))
	svc := services.NewService(db)
	svc.Entitlements = ent

	for ns, want := range map[string]bool{"": true, "team-a": true, "team-b": false} {
		app := &models.App{Name: "agent " + ns, Kind: models.AppKindAgent, Namespace: ns}
		require.NoError(t, db.Create(app).Error)
		p, err := svc.AppEffectivePermissions(app, alice.ID)
		require.NoError(t, err)
		assert.Equal(t, want, p.Linked, "namespace %q", ns)
		e, err := server.namespaceTokenState(ns)
		require.NoError(t, err)
		assert.Equal(t, want, len(e.links) > 0, "the edges of %q agree", ns)
	}
}
