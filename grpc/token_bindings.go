package grpc

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The token binding table (TAS-51): which issuer
// client (issuer, tenant, client) authenticates as which App, per edge
// namespace. Like Apps it is outside the snapshot and its checksum; it
// travels on the SubscribeToChanges stream:
//
//   - the full table when the stream opens and whenever the edge asks
//     (EdgeMessage.token_binding_request);
//   - a delta, from the table this replica last sent that edge, when the
//     table changes (system.token_bindings.changed, relayed to every
//     replica; each pushes to the edges it holds, debounced);
//   - its hash on every heartbeat response, so an edge that missed a
//     change asks for the full table within a heartbeat.
//
// An edge applies a delta only onto the table whose hash is its base_hash.

// tokenBindingsDebounce is how long a change waits for others before the
// tables are pushed.
const tokenBindingsDebounce = time.Second

// tokenBindingsCacheMaxAge bounds how long a cached namespace table is
// used without a change event (tokenBindingTopics): a backstop for a change
// that reaches no event on this replica. Such a change reaches an edge
// within this plus a heartbeat (30 s), about 55 s at worst.
const tokenBindingsCacheMaxAge = 25 * time.Second

// tokenBindingTables caches each namespace's live table and its hash, so a
// push reads a namespace once for all its edges and heartbeats read no
// database. A change event (tokenBindingsChanged) drops the cache at once.
// The tables are shared: never modified.
type tokenBindingTables struct {
	mu sync.Mutex
	// gen counts invalidations: a table read before one is not cached.
	gen    uint64
	tables map[string]cachedTokenBindings
	// users is what every namespace's token user links share, read once
	// for all of them.
	users *userLinkSources
}

type cachedTokenBindings struct {
	table tokenbinding.Table
	hash  string
	// agents is the namespace's suspended or revoked agent Apps
	// (TokenBindingTable.suspended_agent_apps, TAS-124), agentHash its
	// hash (HeartbeatResponse.agent_status_hash).
	agents    []uint32
	agentHash string
	// agentApps is the bound Apps that are agents
	// (TokenBindingTable.agent_apps, TAS-84 znqr.25), sorted, agentAppsHash
	// its hash: a change is sent even if the table's hash is the same.
	agentApps     []uint32
	agentAppsHash string
	// links is the namespace's token user links (TokenBindingTable.user_links,
	// TAS-84 znqr.27), linkHash their hash (HeartbeatResponse.user_links_hash).
	links    []*pb.TokenUserLink
	linkHash string
	at       time.Time
}

// invalidate drops the cached tables.
func (c *tokenBindingTables) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.tables, c.users = nil, nil
}

// emptyTokenBindingsHash is the hash of the empty table.
var emptyTokenBindingsHash = tokenbinding.Table{}.Hash()

// emptyUserLinksHash is the hash of no token user links.
var emptyUserLinksHash = tokenbinding.UserLinksHash(nil)

// namespaceTokenBindings is the table of a namespace (as sent to its edges)
// and its hash, from the cache or read and cached.
func (s *ControlServer) namespaceTokenBindings(namespace string) (tokenbinding.Table, string, error) {
	e, err := s.namespaceTokenState(namespace)
	return e.table, e.hash, err
}

// namespaceTokenState is what a namespace's edges are sent on the token
// binding stream: the table and its hash, and the suspended agent Apps and
// their hash, from the cache or read and cached. An unlicensed namespace's
// edges get the empty table, like no configuration (checked on every
// call, as a licensing change drops no cache), but still the real
// suspended agent Apps: the list replaces the snapshot's statuses on the
// edge, so an empty one would reactivate suspended agents. Its token user
// links are none, like its table: no token acts as a user there.
func (s *ControlServer) namespaceTokenState(namespace string) (cachedTokenBindings, error) {
	ns := models.CanonicalNamespace(namespace)
	e, err := s.readTokenState(ns)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	if !s.namespaceLicensed(ns) {
		e.table, e.hash, e.agentApps = tokenbinding.Table{}, emptyTokenBindingsHash, nil
		e.links, e.linkHash = nil, emptyUserLinksHash
	}
	return e, nil
}

// readTokenState is namespaceTokenState before licensing, for a canonical
// namespace.
func (s *ControlServer) readTokenState(ns string) (cachedTokenBindings, error) {
	c := &s.tokenBindingTables
	c.mu.Lock()
	if e, ok := c.tables[ns]; ok && time.Since(e.at) < tokenBindingsCacheMaxAge {
		c.mu.Unlock()
		return e, nil
	}
	gen := c.gen
	c.mu.Unlock()

	table, err := liveTokenBindings(s.db, ns)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	agents, err := suspendedAgentApps(s.db, ns)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	agentApps, err := boundAgentApps(s.db, table)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	users, err := s.userLinkSources(gen)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	links, err := namespaceUserLinks(s.db, ns, users)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	e := cachedTokenBindings{table: table, hash: table.Hash(), agents: agents, agentHash: tokenbinding.AgentStatusHash(agents), agentApps: agentApps,
		agentAppsHash: tokenbinding.AgentStatusHash(agentApps), links: links, linkHash: tokenbinding.UserLinksHash(links), at: time.Now()}
	c.mu.Lock()
	if c.gen == gen {
		if c.tables == nil {
			c.tables = map[string]cachedTokenBindings{}
		}
		c.tables[ns] = e
	}
	c.mu.Unlock()
	return e, nil
}

// userLinkSources is what every namespace's token user links share, from
// the cache when it was read since the last invalidation (gen) and is
// fresh, or read and cached.
func (s *ControlServer) userLinkSources(gen uint64) (*userLinkSources, error) {
	c := &s.tokenBindingTables
	c.mu.Lock()
	if u := c.users; u != nil && time.Since(u.at) < tokenBindingsCacheMaxAge {
		c.mu.Unlock()
		return u, nil
	}
	c.mu.Unlock()
	u, err := readUserLinkSources(s.db)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.gen == gen {
		c.users = u
	}
	c.mu.Unlock()
	return u, nil
}

// boundAgentApps lists the Apps of table that are agents, sorted: an edge
// narrows their tokens acting for a user from the binding, before the
// snapshot that lists the agent arrives (TAS-84 znqr.25).
func boundAgentApps(db *gorm.DB, table tokenbinding.Table) ([]uint32, error) {
	if len(table) == 0 {
		return nil, nil
	}
	seen := map[uint32]bool{}
	ids := make([]uint32, 0, len(table))
	for _, app := range table {
		if !seen[app] {
			seen[app] = true
			ids = append(ids, app)
		}
	}
	var out []uint32
	for start := 0; start < len(ids); start += 500 {
		end := min(start+500, len(ids))
		var batch []uint32
		if err := db.Model(&models.App{}).Where("kind = ? AND id IN ?", models.AppKindAgent, ids[start:end]).
			Pluck("id", &batch).Error; err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return tokenbinding.AgentStatus(out), nil
}

// suspendedAgentApps lists the agent Apps a canonical namespace's edges may
// serve (global Apps and the namespace's own, not deleted) that are
// suspended or revoked (TAS-124). Suspending one changes the token binding
// table only when it has a token client, so the list travels with the
// table on every push: edges refuse its key and tokens with agent_suspended
// within a push, not at the next snapshot.
func suspendedAgentApps(db *gorm.DB, namespace string) ([]uint32, error) {
	var ids []uint32
	if err := db.Model(&models.App{}).
		Where("kind = ? AND agent_status <> ?", models.AppKindAgent, models.AgentStatusActive).
		Where("(namespace = '' OR namespace = ?)", namespace).
		Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	return tokenbinding.AgentStatus(ids), nil
}

// tokenUserLinks lists the token user links of a canonical namespace
// (TAS-84 znqr.27, identity contract R12): the links of the users who are
// not disabled and not service accounts, under an enabled issuer, each
// with whether the user has a project member App the namespace may serve
// (a global one or its own, not deleted: the user's own access by token
// needs one) and the user's entitlements (znqr.25: what an agent acting
// for the user may reach, narrowed to the resources the namespace serves).
// A link made under another key of its issuer
// than the current one (TokenIssuer.LinkKey) resolves to no user on the
// hub, so it is not sent. Sorted (tokenbinding.UserLinks).
func tokenUserLinks(db *gorm.DB, namespace string) ([]*pb.TokenUserLink, error) {
	u, err := readUserLinkSources(db)
	if err != nil {
		return nil, err
	}
	return namespaceUserLinks(db, namespace, u)
}

// userLinkSources is what every namespace's token user links share: the
// links under each issuer's current key and the users' entitlements, read
// once per change for all namespaces (tokenBindingTables.users). Shared:
// never modified.
type userLinkSources struct {
	rows    []userLinkRow
	userIDs []uint
	ents    map[uint]*pb.UserEntitlements
	// restricted: some user's entitlements list resources, so they are
	// narrowed per namespace (none are without group filtering).
	restricted bool
	at         time.Time
}

type userLinkRow struct {
	IssuerID         uint
	IssuerKey        string
	Subject          string
	UserID           uint
	DefaultProjectID *uint
}

func readUserLinkSources(db *gorm.DB) (*userLinkSources, error) {
	out := &userLinkSources{at: time.Now()}
	var rows []userLinkRow
	if err := db.Model(&models.UserExternalIdentity{}).
		Joins("JOIN users ON users.id = user_external_identities.user_id AND users.deleted_at IS NULL").
		Joins("JOIN token_issuers ON token_issuers.id = user_external_identities.issuer_id").
		Where("token_issuers.enabled = ? AND users.disabled = ? AND users.account_type <> ?", true, false, models.AccountTypeService).
		Select("user_external_identities.issuer_id", "user_external_identities.issuer_key", "user_external_identities.subject",
			"user_external_identities.user_id", "users.default_project_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	var issuers []models.TokenIssuer
	if err := db.Where("enabled = ?", true).Find(&issuers).Error; err != nil {
		return nil, err
	}
	keys := make(map[uint]string, len(issuers))
	for i := range issuers {
		keys[issuers[i].ID] = issuers[i].LinkKey()
	}
	seen := map[uint]bool{}
	for _, r := range rows {
		if k := keys[r.IssuerID]; k == "" || k != r.IssuerKey {
			continue
		}
		out.rows = append(out.rows, r)
		if !seen[r.UserID] {
			seen[r.UserID] = true
			out.userIDs = append(out.userIDs, r.UserID)
		}
	}
	ents, err := services.DelegationEntitlements(db, out.userIDs)
	if err != nil {
		return nil, err
	}
	out.ents = make(map[uint]*pb.UserEntitlements, len(out.userIDs))
	for _, id := range out.userIDs {
		e := tokenbinding.EntitlementsPB(ents[id])
		out.ents[id] = e
		if e != nil && !e.Unrestricted {
			out.restricted = true
		}
	}
	return out, nil
}

// namespaceUserLinks is u as sent to a canonical namespace's edges, with
// whether each user has a member App there, and each user's entitlements
// narrowed to the resources the namespace serves (global ones and its
// own): an edge is never sent another namespace's resource IDs. The links
// themselves (which subject is which user) are global, like users and
// groups, so every namespace's edges see them.
func namespaceUserLinks(db *gorm.DB, namespace string, u *userLinkSources) ([]*pb.TokenUserLink, error) {
	if len(u.rows) == 0 {
		return nil, nil
	}
	members, err := usersWithMemberApp(db, namespace, u.userIDs)
	if err != nil {
		return nil, err
	}
	ents := u.ents
	if u.restricted {
		served, err := namespaceResources(db, namespace)
		if err != nil {
			return nil, err
		}
		ents = make(map[uint]*pb.UserEntitlements, len(u.ents))
		for id, e := range u.ents {
			ents[id] = served.narrow(e)
		}
	}
	out := make([]*pb.TokenUserLink, 0, len(u.rows))
	for _, r := range u.rows {
		l := &pb.TokenUserLink{IssuerId: uint32(r.IssuerID), IssuerKey: r.IssuerKey, Subject: r.Subject, UserId: uint32(r.UserID),
			HasMemberApp: members[r.UserID], Entitlements: ents[r.UserID]}
		if r.DefaultProjectID != nil {
			l.DefaultProjectId = uint32(*r.DefaultProjectID)
		}
		out = append(out, l)
	}
	return tokenbinding.UserLinks(out), nil
}

// servedResources is the IDs of the resources a namespace's edges serve,
// by kind: the global ones and the namespace's own.
type servedResources struct {
	llms, datasources, tools, modelRouters, semanticRouters map[uint32]bool
}

// The namespace matches as for the namespace's bindings and member Apps
// (liveTokenBindings, usersWithMemberApp).
func namespaceResources(db *gorm.DB, namespace string) (*servedResources, error) {
	ids := func(model any) (map[uint32]bool, error) {
		var list []uint32
		if err := db.Model(model).Where("(namespace = '' OR namespace = ?)", namespace).Pluck("id", &list).Error; err != nil {
			return nil, err
		}
		out := make(map[uint32]bool, len(list))
		for _, id := range list {
			out[id] = true
		}
		return out, nil
	}
	out := &servedResources{}
	for _, k := range []struct {
		model any
		into  *map[uint32]bool
	}{
		{&models.LLM{}, &out.llms}, {&models.Datasource{}, &out.datasources}, {&models.Tool{}, &out.tools},
		{&models.ModelRouter{}, &out.modelRouters}, {&models.SemanticRouter{}, &out.semanticRouters},
	} {
		m, err := ids(k.model)
		if err != nil {
			return nil, err
		}
		*k.into = m
	}
	return out, nil
}

// narrow is e with only the resources r serves; nil stays nil (entitled
// to nothing), and an unrestricted user stays so.
func (r *servedResources) narrow(e *pb.UserEntitlements) *pb.UserEntitlements {
	if e == nil || e.Unrestricted {
		return e
	}
	keep := func(ids []uint32, served map[uint32]bool) []uint32 {
		var out []uint32
		for _, id := range ids {
			if served[id] {
				out = append(out, id)
			}
		}
		return out
	}
	return &pb.UserEntitlements{
		LlmIds:            keep(e.LlmIds, r.llms),
		DatasourceIds:     keep(e.DatasourceIds, r.datasources),
		ToolIds:           keep(e.ToolIds, r.tools),
		ModelRouterIds:    keep(e.ModelRouterIds, r.modelRouters),
		SemanticRouterIds: keep(e.SemanticRouterIds, r.semanticRouters),
	}
}

// usersWithMemberApp reports which of userIDs have a project member App a
// canonical namespace may serve (a global one or its own, not deleted).
func usersWithMemberApp(db *gorm.DB, namespace string, userIDs []uint) (map[uint]bool, error) {
	out := map[uint]bool{}
	for start := 0; start < len(userIDs); start += 500 {
		end := min(start+500, len(userIDs))
		var ids []uint
		if err := db.Model(&models.App{}).Distinct("user_id").
			Where("managed_by_project = ? AND user_id IN ?", true, userIDs[start:end]).
			Where("(namespace = '' OR namespace = ?)", namespace).
			Pluck("user_id", &ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			out[id] = true
		}
	}
	return out, nil
}

// tokenBindingMsgKey names a binding table message: a namespace's table
// with hash to, in full (from "") or as the delta from the table with hash
// from, and the user links when it carries them (links, their hash).
type tokenBindingMsgKey struct{ namespace, from, to, agents, agentApps, links string }

// tokenBindingMsgs keeps the messages built for one push's edges, which
// are sent concurrently.
type tokenBindingMsgs struct {
	mu   sync.Mutex
	msgs map[tokenBindingMsgKey]*pb.TokenBindingTable
}

// get returns the message for key, built once; a nil set builds each time.
func (m *tokenBindingMsgs) get(key tokenBindingMsgKey, build func() *pb.TokenBindingTable) *pb.TokenBindingTable {
	if m == nil {
		return build()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	msg := m.msgs[key]
	if msg == nil {
		msg = build()
		if m.msgs == nil {
			m.msgs = map[tokenBindingMsgKey]*pb.TokenBindingTable{}
		}
		m.msgs[key] = msg
	}
	return msg
}

// edgeTokenBindings is what this replica last sent one edge.
type edgeTokenBindings struct {
	mu   sync.Mutex
	sent tokenbinding.Table // nil: nothing sent yet
	hash string
	// agentHash is the hash of the suspended agent Apps sent with it,
	// agentAppsHash that of the bound agent Apps.
	agentHash     string
	agentAppsHash string
	// linkHash is the hash of the token user links sent last.
	linkHash string
	// pushing: a push to this edge is still being sent (pushTokenBindings
	// sends at most one at a time per edge).
	pushing atomic.Bool
	// again: a push found the edge busy, so the sender sends once more
	// when its send returns, then the edge holds the latest table.
	again atomic.Bool
}

// liveTokenBindings reads the table of a canonical namespace
// (models.CanonicalNamespace, never ""): the live bindings of the Apps the
// namespace's edges may serve, global Apps and the namespace's own. A
// binding is live while it is approved, its issuer is enabled, and its App
// would still be served with its App key: the App is active and not
// deleted, its credential (if it has one) is active, and its owner (if any
// is left) is not disabled. Revoking any of these takes the client out of
// the table, which every replica pushes to its edges within about a second
// (tokenBindingsChanged), as fast as an App key is revoked.
// As in snapshot_guardrail_exceptions, the default namespace also matches
// Apps whose namespace is 'default'.
// only, when given, limits the read to those clients.
func liveTokenBindings(db *gorm.DB, namespace string, only ...tokenbinding.Key) (tokenbinding.Table, error) {
	var rows []struct {
		IssuerID     uint
		TenantID     string
		ClientID     string
		AppID        uint
		CredentialID uint
	}
	q := db.Model(&models.AppTokenBinding{}).
		Joins("JOIN apps ON apps.id = app_token_bindings.app_id AND apps.deleted_at IS NULL").
		Joins("JOIN token_issuers ON token_issuers.id = app_token_bindings.issuer_id").
		Joins("LEFT JOIN users ON users.id = apps.user_id AND users.deleted_at IS NULL").
		Where("app_token_bindings.kind = ? AND app_token_bindings.approval_status = ? AND apps.is_active = ? AND token_issuers.enabled = ?", models.AppBindingTokenClient, models.TokenBindingApproved, true, true).
		Where("(users.id IS NULL OR users.disabled = ?)", false).
		// A suspended or revoked agent App is not served (models.App.AgentUsable).
		Where("(apps.kind <> ? OR apps.agent_status = ?)", models.AppKindAgent, models.AgentStatusActive)
	q = q.Where("(apps.namespace = '' OR apps.namespace = ?)", namespace)
	if len(only) > 0 {
		const byKey = "app_token_bindings.issuer_id = ? AND app_token_bindings.tenant_id = ? AND app_token_bindings.client_id = ?"
		match := db.Session(&gorm.Session{NewDB: true})
		for i, k := range only {
			if i == 0 {
				match = match.Where(byKey, k.IssuerID, k.TenantID, k.ClientID)
			} else {
				match = match.Or(byKey, k.IssuerID, k.TenantID, k.ClientID)
			}
		}
		q = q.Where(match)
	}
	if err := q.Select("app_token_bindings.issuer_id", "app_token_bindings.tenant_id", "app_token_bindings.client_id",
		"app_token_bindings.app_id", "apps.credential_id").Scan(&rows).Error; err != nil {
		return nil, err
	}

	// Which of the Apps' credentials are active: read through the
	// Credential model, by ID and state only (never the secret).
	// An App with several bindings has its credential listed once.
	var credIDs []uint
	seen := map[uint]bool{}
	for _, r := range rows {
		if r.CredentialID != 0 && !seen[r.CredentialID] {
			seen[r.CredentialID] = true
			credIDs = append(credIDs, r.CredentialID)
		}
	}
	active := map[uint]bool{}
	if len(credIDs) > 0 {
		var ids []uint
		if err := db.Model(&models.Credential{}).Where("id IN ? AND active = ?", credIDs, true).Pluck("id", &ids).Error; err != nil {
			return nil, err
		}
		for _, id := range ids {
			active[id] = true
		}
	}

	out := make(tokenbinding.Table, len(rows))
	for _, r := range rows {
		if r.CredentialID != 0 && !active[r.CredentialID] {
			continue
		}
		out[tokenbinding.Key{IssuerID: uint32(r.IssuerID), TenantID: r.TenantID, ClientID: r.ClientID}] = uint32(r.AppID)
	}
	return out, nil
}

// sendTokenBindings sends edge, on stream (the edge's current stream, read
// by the caller: a disconnected edge's Stream is nil), its namespace's
// table: in full when full is set or nothing was sent yet, else the delta
// from what was sent, and nothing when that is unchanged. The table is read
// under the edge's lock, so a full table and a delta sent at the same time
// leave in the order they were read.
//
// msgs, when given (a push), keeps the messages built for the push's
// edges: edges of a namespace that hold the same table get the same
// message, built once.
func (s *ControlServer) sendTokenBindings(edge *EdgeInstanceConnection, stream pb.ConfigurationSyncService_SubscribeToChangesServer, full bool, msgs *tokenBindingMsgs) error {
	if stream == nil {
		return fmt.Errorf("edge %s has no stream", edge.EdgeID)
	}
	tb := &edge.tokenBindings
	tb.mu.Lock()
	defer tb.mu.Unlock()
	state, err := s.namespaceTokenState(edge.Namespace)
	if err != nil {
		return fmt.Errorf("read the token binding table: %w", err)
	}
	table, hash := state.table, state.hash
	key := tokenBindingMsgKey{namespace: models.CanonicalNamespace(edge.Namespace), from: tb.hash, to: hash, agents: state.agentHash, agentApps: state.agentAppsHash}
	if full || tb.sent == nil {
		key.from = "" // the full table
	} else if tb.hash == hash && tb.agentHash == state.agentHash && tb.agentAppsHash == state.agentAppsHash && tb.linkHash == state.linkHash {
		return nil
	}
	// The user links go whole, in a full table and in a delta when they
	// changed since those sent last.
	if key.from == "" || tb.linkHash != state.linkHash {
		key.links = state.linkHash
	}
	msg := msgs.get(key, func() *pb.TokenBindingTable {
		var m *pb.TokenBindingTable
		if key.from == "" {
			m = tokenbinding.Full(table)
		} else {
			// An unchanged table (only the suspended agents changed) is an
			// empty delta.
			m = tokenbinding.Delta(tb.sent, tb.hash, table)
		}
		m.SuspendedAgentApps, m.AgentStatusSet = state.agents, true
		m.AgentApps, m.AgentAppsSet = state.agentApps, true
		if key.links != "" {
			m.UserLinks, m.UserLinksSet, m.EntitlementsSet = state.links, true, true
		}
		return m
	})
	if err := stream.Send(&pb.ControlMessage{Message: &pb.ControlMessage_TokenBindings{TokenBindings: msg}}); err != nil {
		// Unknown to us now: the next send is in full.
		tb.sent, tb.hash, tb.agentHash, tb.agentAppsHash, tb.linkHash = nil, "", "", "", ""
		return err
	}
	tb.sent, tb.hash, tb.agentHash, tb.agentAppsHash, tb.linkHash = table, hash, state.agentHash, state.agentAppsHash, state.linkHash
	return nil
}

// agentStatusHash is the hash of a namespace's suspended agent Apps for a
// heartbeat response (cached); "" when it cannot be read (the edge then
// keeps what it holds).
func (s *ControlServer) agentStatusHash(namespace string) string {
	e, err := s.namespaceTokenState(namespace)
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the suspended agent Apps for a heartbeat")
		return ""
	}
	return e.agentHash
}

// userLinksHash is the hash of a namespace's token user links for a
// heartbeat response (cached); "" when they cannot be read (the edge then
// keeps what it holds).
func (s *ControlServer) userLinksHash(namespace string) string {
	e, err := s.namespaceTokenState(namespace)
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the token user links for a heartbeat")
		return ""
	}
	return e.linkHash
}

// tokenBindingHash is the hash of a namespace's table for a heartbeat
// response (cached); "" when it cannot be read (the edge then keeps its
// table).
func (s *ControlServer) tokenBindingHash(namespace string) string {
	_, hash, err := s.namespaceTokenBindings(namespace)
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the token binding table for a heartbeat")
		return ""
	}
	return hash
}

// tokenBindingsChanged drops the cached tables and schedules a push of the
// tables to this replica's edges, once per tokenBindingsDebounce.
func (s *ControlServer) tokenBindingsChanged() {
	s.tokenBindingTables.invalidate()
	s.tokenBindingsPushMu.Lock()
	defer s.tokenBindingsPushMu.Unlock()
	if s.tokenBindingsPushTimer != nil {
		return
	}
	select {
	case <-s.stopping:
		return
	default:
	}
	s.tokenBindingsPushTimer = time.AfterFunc(tokenBindingsDebounce, func() {
		s.tokenBindingsPushMu.Lock()
		s.tokenBindingsPushTimer = nil
		s.tokenBindingsPushMu.Unlock()
		s.pushTokenBindings()
	})
}

// entitlementsChanged pushes the tables now and again at each of
// entitlementsRechecks after the last TopicEntitlementsChanged of a burst
// (the event may come before its transaction commits). One recheck is
// pending at a time: a new event starts them over; Stop cancels them.
func (s *ControlServer) entitlementsChanged() {
	s.tokenBindingsChanged()
	s.tokenBindingsPushMu.Lock()
	defer s.tokenBindingsPushMu.Unlock()
	if old := s.entitlementsRecheckTimer; old != nil {
		old.Stop()
		s.entitlementsRecheckTimer = nil
	}
	s.scheduleEntitlementsRecheck(0)
}

// scheduleEntitlementsRecheck schedules recheck step of
// entitlementsRechecks, under tokenBindingsPushMu.
func (s *ControlServer) scheduleEntitlementsRecheck(step int) {
	select {
	case <-s.stopping:
		return
	default:
	}
	if step >= len(entitlementsRechecks) {
		return
	}
	wait := entitlementsRechecks[step]
	if step > 0 {
		wait -= entitlementsRechecks[step-1]
	}
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		s.tokenBindingsChanged()
		s.tokenBindingsPushMu.Lock()
		defer s.tokenBindingsPushMu.Unlock()
		if s.entitlementsRecheckTimer == t {
			s.entitlementsRecheckTimer = nil
			s.scheduleEntitlementsRecheck(step + 1)
		}
	})
	s.entitlementsRecheckTimer = t
}

// stopTokenBindingsPush cancels a scheduled push and entitlement recheck
// (Stop): none is scheduled after s.stopping closes.
func (s *ControlServer) stopTokenBindingsPush() {
	s.tokenBindingsPushMu.Lock()
	defer s.tokenBindingsPushMu.Unlock()
	if s.tokenBindingsPushTimer != nil {
		s.tokenBindingsPushTimer.Stop()
		s.tokenBindingsPushTimer = nil
	}
	if s.entitlementsRecheckTimer != nil {
		s.entitlementsRecheckTimer.Stop()
		s.entitlementsRecheckTimer = nil
	}
}

// pushTokenBindings sends each edge connected to this replica what changed
// in its namespace's table, read once per namespace (the cache). A
// disconnected edge (its Stream nil until the stale sweep removes it) is
// skipped: it gets the full table when it registers again.
//
// Each edge is sent to in its own goroutine, so an edge whose stream is
// slow (a send blocks on its gRPC flow control) delays no other edge's
// revocation. An edge still sending the previous push is not sent to
// twice: the push marks it, and its sender sends again, the table then
// current, once the send returns. So one send at most is in flight per
// edge, and none piles up. The returned channel closes once the sends
// started here have ended.
func (s *ControlServer) pushTokenBindings() <-chan struct{} {
	type target struct {
		edge   *EdgeInstanceConnection
		stream pb.ConfigurationSyncService_SubscribeToChangesServer
	}
	s.edgeMutex.RLock()
	targets := make([]target, 0, len(s.edgeConnections))
	for _, e := range s.edgeConnections {
		if s.isEdgeStreamActive(e) {
			targets = append(targets, target{e, e.Stream})
		}
	}
	s.edgeMutex.RUnlock()

	// Each namespace's table is read once, here, so the concurrent sends
	// below find it in the cache.
	read := map[string]bool{}
	for _, t := range targets {
		if ns := models.CanonicalNamespace(t.edge.Namespace); !read[ns] {
			read[ns] = true
			if _, _, err := s.namespaceTokenBindings(ns); err != nil {
				logger.Log.Warn().Err(err).Str("namespace", ns).Msg("Failed to read the token binding table for a push")
			}
		}
	}

	msgs := &tokenBindingMsgs{}
	var wg sync.WaitGroup
	for _, t := range targets {
		edge, stream := t.edge, t.stream
		tb := &edge.tokenBindings
		// Marked before the check: the sender in flight, if any, sees it
		// after its send.
		tb.again.Store(true)
		if !tb.pushing.CompareAndSwap(false, true) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			stream, msgs := stream, msgs
			for {
				tb.again.Store(false)
				if err := s.sendTokenBindings(edge, stream, false, msgs); err != nil {
					// The edge catches up from the heartbeat hash.
					logger.Log.Warn().Err(err).Str("edge_id", edge.EdgeID).Msg("Failed to send the token binding table; the edge catches up at its next heartbeat")
				}
				tb.pushing.Store(false)
				// A push that found the edge busy: send the table now
				// current, unless another sender has started.
				if !tb.again.Load() || !tb.pushing.CompareAndSwap(false, true) {
					return
				}
				if stream = s.activeEdgeStream(edge); stream == nil {
					tb.pushing.Store(false)
					return
				}
				msgs = &tokenBindingMsgs{}
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

// activeEdgeStream is edge's stream while it is connected to this replica,
// else nil.
func (s *ControlServer) activeEdgeStream(edge *EdgeInstanceConnection) pb.ConfigurationSyncService_SubscribeToChangesServer {
	s.edgeMutex.RLock()
	defer s.edgeMutex.RUnlock()
	if s.edgeConnections[edge.EdgeID] != edge || !s.isEdgeStreamActive(edge) {
		return nil
	}
	return edge.Stream
}
