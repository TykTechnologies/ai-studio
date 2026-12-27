package services

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// switchedOffEdge is an edge with user alice (member App 1 in her default
// project), ordinary App 5 bound to client bound-cli, and agent App bot
// bound to client bot-client, subject support-bot and a SPIFFE ID.
type switchedOffEdge struct {
	db    *gorm.DB
	store *TokenBindingStore
	a     *TokenAuthenticator
	auth  func(token string) (*TokenAuthentication, error)
	asks  *provisionRequests
	bot   uint32
	// synced: with full credential sync, which a user's own access needs.
	synced bool
}

const switchedOffSPIFFE = "spiffe://example.org/bot"

// newSwitchedOffEdge builds one; synced: with full credential sync.
func newSwitchedOffEdge(t *testing.T, db *gorm.DB, synced bool) *switchedOffEdge {
	t.Helper()
	resetInstalledTokenAuth(t)
	resetAgents(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	newEdgeProjectsFixture(t, db, 1)
	installUserIssuer(t, true)
	tokenauth.Register(func() tokenauth.Validator { return userValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	bot := &database.App{Name: "support-bot", IsActive: true}
	bot.ID = 500 // past the fixture's own
	require.NoError(t, db.Create(bot).Error)
	keepLists(t, db)
	e := &switchedOffEdge{db: db, asks: &provisionRequests{}, bot: uint32(bot.ID), synced: synced}
	e.restart(t)
	e.push(t, false, false, false)
	return e
}

// restart stops the edge, which stores its latest lists, and starts it again
// without its hub.
func (e *switchedOffEdge) restart(t *testing.T) {
	t.Helper()
	if e.store != nil {
		e.store.Close()
	}
	e.store = restartEdge(t, e.db)
	a := NewTokenAuthenticator(e.db, tokenFakeDecrypt, e.store)
	if e.synced {
		a.SetCredentialSync(currentCredentialList(t, e.db))
	}
	a.SetUserProvisionRequester(e.asks.publish)
	e.a = a
	e.auth = func(token string) (*TokenAuthentication, error) {
		if token == "svid" {
			return a.authenticateWorkload(context.Background(), &tokenauth.Result{SPIFFEID: switchedOffSPIFFE, Identity: attestedWorkload(switchedOffSPIFFE)})
		}
		return a.AuthenticateRequest(context.Background(), "Bearer "+token, EndpointTokenAuthSetting{}, "")
	}
}

func switchedOffBot(app uint32, status string) *pb.AgentAppConfig {
	return &pb.AgentAppConfig{AppId: app, Status: status, Bindings: []*pb.AgentBindingConfig{
		{Kind: models.AppBindingTokenClient, IssuerId: 7, TenantId: "t", Value: "bot-client"},
		{Kind: models.AppBindingTokenSubject, IssuerId: 7, TenantId: "t", Value: "support-bot"},
		{Kind: models.AppBindingSPIFFE, Value: switchedOffSPIFFE},
	}}
}

// push applies what the hub sends with App 5, the agent or alice off.
func (e *switchedOffEdge) push(t *testing.T, appOff, botOff, aliceOff bool) {
	t.Helper()
	key := func(id string) tokenbinding.Key { return tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: id} }
	msg := tokenbinding.Full(tokenbinding.Table{
		key("bound-cli"): {AppID: 5, Off: appOff}, key("bot-client"): {AppID: e.bot, Off: botOff}})
	msg.SpiffeBindings = &pb.SPIFFEBindings{}
	if !botOff { // the hub lists the SPIFFE IDs of agents it serves
		msg.SpiffeBindings.Bindings = []*pb.SPIFFEBinding{{SpiffeId: switchedOffSPIFFE, AppId: e.bot}}
	}
	require.NoError(t, e.store.Apply(msg))
	lists := agentsList(switchedOffBot(e.bot, models.AgentStatusActive))
	lists.AgentStatusSet = true
	if botOff {
		lists.Agents[0].Status = models.AgentStatusSuspended
		lists.SuspendedAgentApps = []uint32{e.bot}
	}
	require.NoError(t, e.store.ApplyAgentLists(lists))
	alice := tokenUserLink("alice", edgeUser, 1)
	if aliceOff { // as the hub sends it
		alice = &pb.TokenUserLink{IssuerId: 7, IssuerKey: alice.IssuerKey, Subject: "alice", UserId: edgeUser, Disabled: true}
	}
	require.NoError(t, e.store.ApplyUserLinks(true, []*pb.TokenUserLink{alice}))
}

func eachCredentialSync(t *testing.T, f func(t *testing.T, e *switchedOffEdge)) {
	t.Helper()
	for name, synced := range map[string]bool{"with full credential sync": true, "without": false} {
		t.Run(name, func(t *testing.T) { f(t, newSwitchedOffEdge(t, setupEdgeSyncTestDB(t), synced)) })
	}
}

// TAS-84 znqr.427: a verified subject linked to a disabled user is refused
// whichever App or agent carries the token, and the hub is not asked to
// provision it. An unknown or an asserted subject is treated as before.
func TestTokenAuthenticator_DisabledUser(t *testing.T) {
	eachCredentialSync(t, func(t *testing.T, e *switchedOffEdge) {
		carriers := map[string]uint32{
			"user:alice:bound-cli":           5,
			"user:alice:bot-client":          e.bot,
			"act:alice:chat-ui:support-bot":  e.bot,
			"act:alice:bound-cli:bot-client": 5,
		}
		if e.synced {
			carriers["user:alice:chat-ui"] = 1
		}
		served := func(when string) {
			t.Helper()
			for token, app := range carriers {
				got, err := e.auth(token)
				require.NoError(t, err, "%s: %s", when, token)
				assert.EqualValues(t, app, got.AppID, "%s: %s", when, token)
			}
		}
		served("enabled")

		e.push(t, false, false, true)
		carriers["user:alice:chat-ui"] = 1 // her own access
		for token := range carriers {
			_, err := e.auth(token)
			assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), token)
		}
		_, err := e.auth("user:alice:bound-cli")
		var refusal *BoundRefusal
		require.ErrorAs(t, err, &refusal, "the refusal names the App, for the log")
		assert.EqualValues(t, 5, refusal.AppID)
		assert.Empty(t, e.asks.all(), "the hub is not asked to provision a disabled user")
		_, ok := e.store.EntitlementsOf(edgeUser)
		assert.False(t, ok, "no entitlements are held for her")

		// Not affected: an asserted subject, an unknown one, the client's own token.
		for _, token := range []string{"asserted:alice:bound-cli", "user:carol:bound-cli", "cc:bound-cli"} {
			got, err := e.auth(token)
			require.NoError(t, err, token)
			assert.EqualValues(t, 5, got.AppID, token)
		}
		_, err = e.auth("user:carol:bot-client")
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "an unknown subject of an agent, as before")
		assert.Len(t, e.asks.all(), 1, "and the hub is asked about it")
		got, err := e.auth("asserted:alice:bot-client")
		require.NoError(t, err)
		assert.EqualValues(t, e.bot, got.AppID)
		assert.Zero(t, got.ForUserID, "the agent's own access")

		e.push(t, false, false, false)
		if !e.synced {
			delete(carriers, "user:alice:chat-ui")
		}
		served("enabled again")
	})
}

// TAS-84 znqr.428: a client whose App is switched off is refused, never
// served as the user's own access nor as the actor's agent; served again
// once the App is back on.
func TestTokenAuthenticator_ClientOfASwitchedOffApp(t *testing.T) {
	eachCredentialSync(t, func(t *testing.T, e *switchedOffEdge) {
		carriers := []string{"user:alice:bound-cli", "act:alice:bound-cli:support-bot", "cc:bound-cli", "asserted:alice:bound-cli", "user:carol:bound-cli"}
		asActor := "act:alice:chat-ui:bound-cli"
		e.push(t, true, false, false)
		for _, token := range append([]string{asActor}, carriers...) {
			_, err := e.auth(token)
			assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err), token)
		}
		assert.Empty(t, e.asks.all())
		if e.synced {
			got, err := e.auth("user:alice:chat-ui")
			require.NoError(t, err)
			assert.EqualValues(t, 1, got.AppID, "alice's other clients are not affected")
		}

		e.push(t, false, false, false)
		for _, token := range carriers {
			got, err := e.auth(token)
			require.NoError(t, err, token)
			assert.EqualValues(t, 5, got.AppID, token)
		}
		if e.synced {
			got, err := e.auth(asActor)
			require.NoError(t, err)
			assert.EqualValues(t, 1, got.AppID, "an ordinary App's client is no agent: alice's own access")
		}
	})
}

// An agent App switched off (its credential or owner: the hub lists it as
// suspended) is refused by its client, as an actor and by its SPIFFE ID.
func TestTokenAuthenticator_SwitchedOffAgent(t *testing.T) {
	eachCredentialSync(t, func(t *testing.T, e *switchedOffEdge) {
		carriers := []string{"cc:bot-client", "user:alice:bot-client", "act:alice:chat-ui:bot-client", "act:alice:chat-ui:support-bot",
			"act:alice:bound-cli:bot-client", "act:alice:bound-cli:support-bot", "svid"}
		for _, token := range carriers {
			got, err := e.auth(token)
			require.NoError(t, err, token)
			if strings.Contains(token, "bound-cli") {
				assert.EqualValues(t, 5, got.AppID, token) // the client's App, the agent acting
				assert.EqualValues(t, edgeUser, got.ForUserID, token)
			} else {
				assert.EqualValues(t, e.bot, got.AppID, token)
			}
		}
		e.push(t, false, true, false)
		for _, token := range carriers {
			_, err := e.auth(token)
			assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), token)
		}
		e.push(t, false, false, false)
		for _, token := range carriers {
			_, err := e.auth(token)
			assert.NoError(t, err, token)
		}

		// The binding table alone (the registry still has the agent on).
		require.NoError(t, e.store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bot-client"}: {AppID: e.bot, Off: true}})))
		for _, token := range carriers[:3] {
			_, err := e.auth(token)
			assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), token)
		}
	})
}

// An acting agent that the binding table names before the edge's agent list
// has it is a retryable 503, through an ordinary App's client and through
// another agent's, with and without a person: the proxy finds the agent's
// grants by the list, and would leave them out.
func TestTokenAuthenticator_ActingAgentNotListedYet(t *testing.T) {
	eachCredentialSync(t, func(t *testing.T, e *switchedOffEdge) {
		const late = 501
		// The edge holds its App: only the list lacks it.
		app := &database.App{Name: "late", IsActive: true}
		app.ID = late
		require.NoError(t, e.db.Create(app).Error)
		key := func(id string) tokenbinding.Key { return tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: id} }
		msg := tokenbinding.Full(tokenbinding.Table{key("bound-cli"): {AppID: 5}, key("bot-client"): {AppID: e.bot}, key("late-client"): {AppID: late}})
		msg.AgentApps, msg.AgentAppsSet = []uint32{e.bot, late}, true
		require.NoError(t, e.store.Apply(msg))
		tokens := map[string]uint32{"act:alice:bound-cli:late-client": 5, "act:alice:bot-client:late-client": e.bot,
			"act::bound-cli:late-client": 5, "act::bot-client:late-client": e.bot}
		for token := range tokens {
			_, err := e.auth(token)
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, token)
		}
		// The last one is its own client's agent: its App's access is all there is.
		for token, app := range map[string]uint32{"cc:bound-cli": 5, "act:alice:bot-client:bot-client": e.bot, "act:alice:bound-cli:bot-client": 5,
			"act:alice:late-client:late-client": late} {
			got, err := e.auth(token)
			require.NoError(t, err, "%s: not affected", token)
			assert.EqualValues(t, app, got.AppID, token)
		}

		lists := agentsList(switchedOffBot(e.bot, models.AgentStatusActive), &pb.AgentAppConfig{AppId: late, Status: models.AgentStatusActive,
			Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenClient, IssuerId: 7, TenantId: "t", Value: "late-client"}}})
		require.NoError(t, e.store.ApplyAgentLists(lists))
		for token, app := range tokens {
			got, err := e.auth(token)
			require.NoError(t, err, "listed: %s", token)
			assert.EqualValues(t, app, got.AppID, token)
		}

		// The table has another agent for the client than the list: the proxy
		// would limit the request to the wrong agent's grants.
		msg.Bindings[slices.IndexFunc(msg.Bindings, func(b *pb.TokenBinding) bool { return b.ClientId == "bot-client" })].AppId = late
		msg.Hash = ""
		require.NoError(t, e.store.Apply(msg))
		_, err := e.auth("act:alice:bound-cli:bot-client")
		assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
	})
}

// permittedValidator is userValidator with permissions, which
// auto-provisioning needs; it notes each token it validated.
type permittedValidator struct {
	userValidator
	validated chan string
}

func (v permittedValidator) Validate(ctx context.Context, credential string, issuers []uint) (*tokenauth.Result, error) {
	res, err := v.userValidator.Validate(ctx, credential, issuers)
	if err == nil {
		res.Permissions = []string{"chat"}
	}
	v.validated <- credential
	return res, err
}

// A client whose App is switched off while requests resolve it: each request
// that waits for the one answer is refused as itself, with its own subject,
// and the hub is not asked to provision a user.
func TestTokenAuthenticator_SwitchedOffWhileResolving(t *testing.T) {
	e := newSwitchedOffEdge(t, setupEdgeSyncTestDB(t), true)
	validator := permittedValidator{validated: make(chan string, 2)}
	tokenauth.Register(func() tokenauth.Validator { return validator })
	installTokenAuth([]*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: tokenUserIssuerURL, SubjectClaim: "sub", Adapter: "generic", Enabled: true, JitProvisioning: true}},
		&pb.TokenAuthSettingsConfig{AutoProvisionEnabled: true, ProvisionTimeoutSeconds: 3})
	a := NewTokenAuthenticator(e.db, tokenFakeDecrypt, e.store)
	a.SetUserProvisionRequester(e.asks.publish)
	a.SetTokenClientResolver(&fakeTokenClients{answer: func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		t.Error("the hub is asked about a client the table names")
		return nil, errors.New("not expected")
	}})

	// The resolution both requests wait for, held until the App is off.
	key := tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "new-cli"}
	release := make(chan struct{})
	a.clients.flights.DoChan(fmt.Sprintf("%d\x00%s\x00%s", key.IssuerID, key.TenantID, key.ClientID), func() (any, error) {
		<-release
		return a.resolveClientOnce(context.Background(), &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", TenantID: "t", ClientID: key.ClientID}, key, false, time.Second)
	})
	type answer struct {
		subject string
		err     error
	}
	answers := make(chan answer, 2)
	for _, subject := range []string{"carol", "dave"} {
		go func() {
			_, err := a.AuthenticateRequest(context.Background(), "Bearer user:"+subject+":new-cli", EndpointTokenAuthSetting{}, "")
			answers <- answer{subject, err}
		}()
	}
	<-validator.validated
	<-validator.validated
	// Both are about to wait. One that is late finds the binding itself, and
	// is refused the same way.
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, e.store.Apply(tokenbinding.Full(tokenbinding.Table{key: {AppID: 5, Off: true}})))
	close(release)
	for range 2 {
		got := <-answers
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(got.err), got.subject)
		var refused *BoundRefusal
		require.ErrorAs(t, got.err, &refused, got.subject)
		assert.EqualValues(t, 5, refused.AppID)
		assert.Equal(t, got.subject, refused.Identity.Subject.ID, "its own identity")
	}
	assert.Empty(t, e.asks.all(), "no user is provisioned")
}

// An edge restarted without its hub goes on refusing what was switched off,
// also when a newer snapshot, which does not say that an agent's key or owner
// is off, has the agent active. When it cannot read its agent lists, a token
// with a verified actor is a retryable 503, through an ordinary App's client
// too, never that App's own access.
func TestTokenAuthenticator_SwitchedOffAfterARestart(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		e := newSwitchedOffEdge(t, db, true)
		stays := func(check func(when string)) {
			t.Helper()
			check("pushed")
			e.restart(t)
			check("restarted")
			holdSnapshotAgents([]*pb.AgentAppConfig{switchedOffBot(e.bot, models.AgentStatusActive)})
			check("newer snapshot")
		}

		agentTokens := []string{"cc:bot-client", "act:alice:chat-ui:support-bot", "act:alice:bound-cli:support-bot", "svid"}
		e.push(t, false, true, false)
		stays(func(when string) {
			for _, token := range agentTokens {
				_, err := e.auth(token)
				assert.Equal(t, authidentity.ErrAgentSuspended, identityCode(t, err), "%s: %s", when, token)
			}
		})
		e.push(t, true, false, false)
		stays(func(when string) {
			for _, token := range []string{"cc:bound-cli", "user:alice:bound-cli", "act:alice:bound-cli:support-bot", "act:alice:chat-ui:bound-cli"} {
				_, err := e.auth(token)
				assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err), "%s: %s", when, token)
			}
		})
		e.push(t, false, false, true)
		stays(func(when string) {
			for _, token := range []string{"user:alice:chat-ui", "user:alice:bound-cli", "user:alice:bot-client", "act:alice:bound-cli:support-bot"} {
				_, err := e.auth(token)
				assert.Equal(t, authidentity.ErrSubjectNotProvisioned, identityCode(t, err), "%s: %s", when, token)
			}
		})

		e.push(t, false, false, false)
		e.store.Close() // the lists are stored
		require.NoError(t, db.Model(&database.HubList{}).Where("1 = 1").Update("data", []byte("damaged")).Error)
		e.restart(t)
		for _, token := range []string{"act:alice:chat-ui:support-bot", "act:alice:bound-cli:support-bot", "act:alice:bound-cli:stranger"} {
			_, err := e.auth(token)
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "%s: the lists cannot be read", token)
		}
		for _, token := range []string{"user:alice:bound-cli", "cc:bound-cli"} {
			got, err := e.auth(token)
			require.NoError(t, err, "%s: no actor but the client itself: not affected", token)
			assert.EqualValues(t, 5, got.AppID, token)
		}
		e.push(t, false, false, false)
		got, err := e.auth("act:alice:bound-cli:support-bot")
		require.NoError(t, err, "the control plane is back")
		assert.EqualValues(t, 5, got.AppID)
		assert.EqualValues(t, edgeUser, got.ForUserID)
	})
}

// What is switched off is stored: a restarted edge refuses it before the
// control plane answers. Rows stored by a release without the two columns
// load as switched on.
func TestTokenBindingStore_SwitchedOffIsStored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "edge.db")
	db := openFileDB(t, path)
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	on, off := tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "on"}, tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "off"}
	table := tokenbinding.Table{on: {AppID: 5}, off: {AppID: 6}}
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	updated := tokenbinding.Table{on: {AppID: 5}, off: {AppID: 6, Off: true}}
	require.NoError(t, store.Apply(tokenbinding.Delta(table, table.Hash(), updated)))
	alice := tokenUserLink("alice", 42, 1)
	bob := &pb.TokenUserLink{IssuerId: 7, IssuerKey: alice.IssuerKey, Subject: "bob", UserId: 43, Disabled: true}
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{alice, bob}))

	restarted, err := NewTokenBindingStore(openFileDB(t, path))
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	assert.Equal(t, updated.Hash(), restarted.Hash())
	assert.Equal(t, store.UserLinksHash(), restarted.UserLinksHash())
	b, _ := restarted.Lookup(7, "t", "off")
	assert.Equal(t, tokenbinding.Binding{AppID: 6, Off: true}, b)
	l, _ := restarted.LookupUser(7, "bob")
	assert.True(t, l.Disabled)

	require.NoError(t, db.Migrator().DropColumn(&database.TokenBinding{}, "app_off"))
	require.NoError(t, db.Migrator().DropColumn(&database.TokenUserLink{}, "disabled"))
	upgraded, err := NewTokenBindingStore(openFileDB(t, path)) // migrates
	require.NoError(t, err)
	t.Cleanup(upgraded.Close)
	assert.Equal(t, table.Hash(), upgraded.Hash(), "loaded; the hub's heartbeat hash then has it fetch the current table")
	_, ok := upgraded.LookupUser(7, "alice")
	assert.True(t, ok)
	require.NoError(t, upgraded.Apply(tokenbinding.Full(updated)))
	assert.Equal(t, updated.Hash(), upgraded.Hash())
}
