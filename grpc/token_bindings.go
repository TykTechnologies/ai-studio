package grpc

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/types/known/timestamppb"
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
// database. A change event (tokenBindingsChanged) drops the cache at once;
// an entitlement change (userLinksChanged) drops only the token user links,
// which are all that the entitlements are part of. The tables are shared:
// never modified.
type tokenBindingTables struct {
	mu sync.Mutex
	// gen counts invalidations of the tables: a table read before one is
	// not cached. usersGen counts those of the token user links (every
	// invalidation of the tables is one of the links too).
	gen, usersGen uint64
	// tables holds each namespace's table, suspended and bound agent Apps;
	// links its token user links.
	tables map[string]cachedTokenBindings
	links  map[string]cachedUserLinks
	// users is what every namespace's token user links share, read once
	// for all of them.
	users *userLinkSources
	// reads coalesces concurrent reads of users and of a namespace's links
	// (keyed by usersGen): a burst of heartbeats after a change reads once.
	reads singleflight.Group
	// beforeFlight, when set (tests only), is called with a flight's key
	// after the cache was found empty and before the flight is joined.
	beforeFlight func(key string)
}

// cachedUserLinks is a namespace's token user links, their hash and that of
// the groups they carry.
type cachedUserLinks struct {
	links      []*pb.TokenUserLink
	hash       string
	groupsHash string
	at         time.Time
}

type cachedTokenBindings struct {
	table tokenbinding.Table
	hash  string
	// agents is the namespace's suspended, revoked or switched off agent
	// Apps (TokenBindingTable.suspended_agent_apps, TAS-124), agentHash its
	// hash (HeartbeatResponse.agent_status_hash).
	agents    []uint32
	agentHash string
	// agentApps is the bound Apps that are agents
	// (TokenBindingTable.agent_apps, TAS-84 znqr.25), sorted, agentAppsHash
	// its hash: a change is sent even if the table's hash is the same.
	agentApps     []uint32
	agentAppsHash string
	// agentCfgs is the namespace's agent Apps with what an edge enforces
	// for each (TokenBindingTable.agents), agentCfgsHash their hash
	// (HeartbeatResponse.agents_hash); "" when they are not sent.
	agentCfgs     []*pb.AgentAppConfig
	agentCfgsHash string
	// spiffe is the namespace's live SPIFFE bindings
	// (TokenBindingTable.spiffe_bindings), spiffeHash their hash
	// (HeartbeatResponse.spiffe_bindings_hash).
	spiffe     []*pb.SPIFFEBinding
	spiffeHash string
	// links is the namespace's token user links (TokenBindingTable.user_links,
	// TAS-84 znqr.27), linkHash their hash (HeartbeatResponse.user_links_hash).
	// groupsHash is the hash of the groups the links carry
	// (HeartbeatResponse.user_groups_hash, znqr.312).
	links      []*pb.TokenUserLink
	linkHash   string
	groupsHash string
	at         time.Time
	// readAt is the database's clock after the last row was read, zero when
	// it could not be read (TokenBindingTable.read_at). A snapshot's
	// (ConfigurationSnapshot.read_at) is taken before its first row. Keep the
	// two different: a snapshot then counts as newer only when it was read
	// entirely after the table. When the two were read at the same time the
	// table wins; if it is the older after all, the next read has another
	// hash and is sent, within about 55 s (tokenBindingsCacheMaxAge and a
	// heartbeat). A table wrongly set aside for a snapshot would never be
	// sent again, as its hash is the one the edge holds.
	readAt time.Time
}

// linksHash names the links with the groups they carry: they are sent again
// when either changed.
func (e *cachedTokenBindings) linksHash() string { return e.linkHash + "/" + e.groupsHash }

// invalidate drops the cached tables and token user links.
func (c *tokenBindingTables) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.usersGen++
	c.tables, c.links, c.users = nil, nil, nil
}

// invalidateUsers drops the cached token user links only: the users'
// links, member Apps and entitlements are read again, the tables are not.
func (c *tokenBindingTables) invalidateUsers() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usersGen++
	c.links, c.users = nil, nil
}

// emptyTokenBindingsHash is the hash of the empty table.
var emptyTokenBindingsHash = tokenbinding.Table{}.Hash()

// emptyUserLinksHash is the hash of no token user links.
var emptyUserLinksHash = tokenbinding.UserLinksHash(nil)

// emptyUserGroupsHash is the hash of their groups.
var emptyUserGroupsHash = tokenbinding.UserGroupsHash(nil)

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
	if !s.namespaceLicensed(ns) {
		// Its links are not read: none are sent.
		e, err := s.readBindingState(ns)
		if err != nil {
			return cachedTokenBindings{}, err
		}
		// The agent list's hash goes with it: the hash describes what is
		// sent, so a change to the withheld list sends nothing.
		e.table, e.hash, e.agentApps, e.agentAppsHash = tokenbinding.Table{}, emptyTokenBindingsHash, nil, tokenbinding.AgentStatusHash(nil)
		e.links, e.linkHash, e.groupsHash = nil, emptyUserLinksHash, emptyUserGroupsHash
		e.spiffe, e.spiffeHash = nil, tokenbinding.SPIFFEBindingsHash(nil)
		// Configuration: none is sent. The edge keeps the entries it has
		// (after a full table, its snapshot's), and the suspended list
		// suspends any of them.
		e.agentCfgs, e.agentCfgsHash = nil, ""
		return e, nil
	}
	return s.readTokenState(ns)
}

// readTokenState is namespaceTokenState before licensing, for a canonical
// namespace: its tables and its token user links, each from its cache.
func (s *ControlServer) readTokenState(ns string) (cachedTokenBindings, error) {
	e, err := s.readBindingState(ns)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	l, err := s.namespaceLinks(ns)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	e.links, e.linkHash, e.groupsHash = l.links, l.hash, l.groupsHash
	return e, nil
}

// readBindingState is a canonical namespace's table and its suspended and
// bound agent Apps, from the cache or read and cached.
func (s *ControlServer) readBindingState(ns string) (cachedTokenBindings, error) {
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
	agentApps, err := boundAgentApps(s.db, table)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	agentCfgs, err := namespaceAgentApps(s.db, ns)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	agents := suspendedAgentApps(agentCfgs)
	spiffe, err := liveSPIFFEBindings(s.db, ns, agentCfgs)
	if err != nil {
		return cachedTokenBindings{}, err
	}
	e := cachedTokenBindings{spiffe: spiffe, spiffeHash: tokenbinding.SPIFFEBindingsHash(spiffe), readAt: s.readClock(), table: table, hash: table.Hash(), agents: agents, agentHash: tokenbinding.AgentStatusHash(agents), agentApps: agentApps,
		agentAppsHash: tokenbinding.AgentStatusHash(agentApps), agentCfgs: agentCfgs, agentCfgsHash: tokenbinding.AgentsHash(agentCfgs), at: time.Now()}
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

// readClock is the database's clock, which every replica shares: what one
// replica read is compared on the edge with what another did. Zero when it
// cannot be read.
func (s *ControlServer) readClock() time.Time {
	now, err := s.DatabaseTime(context.Background())
	if err != nil {
		logger.Log.Warn().Err(err).Msg("Failed to read the database's clock; edges use the pushed agent Apps before the snapshot's")
		return time.Time{}
	}
	return now
}

// readAtProto is a readClock for a message, unset when it is not known.
func readAtProto(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// namespaceLinks is a canonical namespace's token user links and their
// hash, from the cache or read (once for concurrent callers) and cached.
func (s *ControlServer) namespaceLinks(ns string) (cachedUserLinks, error) {
	c := &s.tokenBindingTables
	c.mu.Lock()
	if l, ok := c.links[ns]; ok && time.Since(l.at) < tokenBindingsCacheMaxAge {
		c.mu.Unlock()
		return l, nil
	}
	gen := c.usersGen
	c.mu.Unlock()
	key := fmt.Sprintf("links/%d/%s", gen, ns)
	if c.beforeFlight != nil {
		c.beforeFlight(key)
	}
	v, err, _ := c.reads.Do(key, func() (any, error) {
		// A flight for this key that ended between the check above and
		// this call cached its links: use them rather than read again.
		c.mu.Lock()
		if l, ok := c.links[ns]; ok && time.Since(l.at) < tokenBindingsCacheMaxAge {
			c.mu.Unlock()
			return l, nil
		}
		c.mu.Unlock()
		users, err := s.userLinkSources(gen)
		if err != nil {
			return nil, err
		}
		links, err := namespaceUserLinks(s.db, ns, users)
		if err != nil {
			return nil, err
		}
		l := cachedUserLinks{links: links, hash: tokenbinding.UserLinksHash(links), groupsHash: tokenbinding.UserGroupsHash(links), at: time.Now()}
		c.mu.Lock()
		if c.usersGen == gen {
			if c.links == nil {
				c.links = map[string]cachedUserLinks{}
			}
			c.links[ns] = l
		}
		c.mu.Unlock()
		return l, nil
	})
	if err != nil {
		return cachedUserLinks{}, err
	}
	return v.(cachedUserLinks), nil
}

// userLinkSources is what every namespace's token user links share, from
// the cache when it was read since the last invalidation (gen, a usersGen)
// and is fresh, or read (once for concurrent callers) and cached.
func (s *ControlServer) userLinkSources(gen uint64) (*userLinkSources, error) {
	c := &s.tokenBindingTables
	c.mu.Lock()
	if u := c.users; u != nil && time.Since(u.at) < tokenBindingsCacheMaxAge {
		c.mu.Unlock()
		return u, nil
	}
	c.mu.Unlock()
	key := fmt.Sprintf("users/%d", gen)
	if c.beforeFlight != nil {
		c.beforeFlight(key)
	}
	v, err, _ := c.reads.Do(key, func() (any, error) {
		// A flight that ended between the check above and this call (a
		// reader of another namespace) cached the users: one read per
		// change, however the readers interleave (midsommar-clean-936b).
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
		if c.usersGen == gen {
			c.users = u
		}
		c.mu.Unlock()
		return u, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*userLinkSources), nil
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
	for _, b := range table {
		if !seen[b.AppID] {
			seen[b.AppID] = true
			ids = append(ids, b.AppID)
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

// suspendedAgentApps lists the agent Apps of agents (namespaceAgentApps)
// that are not active: suspended or revoked (TAS-124), or switched off.
// Suspending one changes the token binding table only when it has a token
// client, so the list travels with the table on every push: edges refuse its
// key and tokens with agent_suspended within a push, not at the next
// snapshot.
func suspendedAgentApps(agents []*pb.AgentAppConfig) []uint32 {
	var ids []uint32
	for _, a := range agents {
		if a.Status != models.AgentStatusActive {
			ids = append(ids, a.AppId)
		}
	}
	return tokenbinding.AgentStatus(ids)
}

// appState is what decides whether an App's key and its clients' tokens
// are served (appServed).
type appState struct {
	AppID         uint
	Kind          string
	AgentStatus   string
	IsActive      bool
	CredentialID  uint
	OwnerDisabled *bool // nil: no owner
}

// appStateColumns selects an appState from apps joined by joinAppOwner.
const appStateColumns = "apps.id AS app_id, apps.kind, apps.agent_status, apps.is_active, apps.credential_id, users.disabled AS owner_disabled"

// joinAppOwner joins an App's owner as users: none for an App its project
// owns, whose user_id only records its creator (models.App.OwnerUserID).
func joinAppOwner(q *gorm.DB) *gorm.DB {
	return q.Joins("LEFT JOIN users ON users.id = apps.user_id AND apps.owner_type <> ? AND users.deleted_at IS NULL", models.AppOwnerProject)
}

// appServed returns whether each of apps is served: active, not a suspended
// or revoked agent (models.App.AgentUsable), its credential (if it has one)
// active and its owner (if any is left) not disabled.
func appServed(db *gorm.DB, apps []appState) (func(appState) bool, error) {
	// Which credentials are active: read through the Credential model, by
	// ID and state only (never the secret). Each is listed once.
	var credIDs []uint
	seen := map[uint]bool{}
	for _, a := range apps {
		if a.CredentialID != 0 && !seen[a.CredentialID] {
			seen[a.CredentialID] = true
			credIDs = append(credIDs, a.CredentialID)
		}
	}
	active := map[uint]bool{}
	for ids := range slices.Chunk(credIDs, 500) {
		var on []uint
		if err := db.Model(&models.Credential{}).Where("id IN ? AND active = ?", ids, true).Pluck("id", &on).Error; err != nil {
			return nil, err
		}
		for _, id := range on {
			active[id] = true
		}
	}
	return func(a appState) bool {
		app := models.App{Kind: a.Kind, AgentStatus: a.AgentStatus}
		return a.IsActive && app.AgentUsable() &&
			(a.CredentialID == 0 || active[a.CredentialID]) && (a.OwnerDisabled == nil || !*a.OwnerDisabled)
	}, nil
}

// tokenUserLinks lists the token user links of a canonical namespace
// (TAS-84 znqr.27, identity contract R12): the links of the users who are
// not service accounts, under an enabled issuer. Each says whether the user
// has a project member App the namespace may serve (a global one or its own,
// not deleted: the user's own access by token needs one) and carries the
// user's entitlements (znqr.25: what an agent acting for the user may reach,
// narrowed to the resources the namespace serves). A disabled user's link
// only says so (znqr.427): an edge refuses the subject.
// A link made under another key of its issuer than the current one
// (TokenIssuer.LinkKey) resolves to no user on the hub, so it is not sent.
// Sorted (tokenbinding.UserLinks).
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
	userIDs []uint // of the users who are not disabled
	ents    map[uint]*delegation.Entitlements
	// restricted: some user's entitlements list resources, so they are
	// narrowed per namespace (none are without group filtering).
	restricted bool
	at         time.Time
}

// userLinkRow is a link an edge can resolve (services.EdgeTokenUserLinks).
type userLinkRow = services.EdgeTokenUserLink

// readUserLinkSources reads the links of userIDs, of every user when none
// are given.
func readUserLinkSources(db *gorm.DB, userIDs ...uint) (*userLinkSources, error) {
	out := &userLinkSources{at: time.Now()}
	rows, err := services.EdgeTokenUserLinks(db, userIDs...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	seen := map[uint]bool{}
	for _, r := range rows {
		out.rows = append(out.rows, r)
		if !seen[r.UserID] && !r.Disabled {
			seen[r.UserID] = true
			out.userIDs = append(out.userIDs, r.UserID)
		}
	}
	ents, err := services.DelegationEntitlements(db, out.userIDs)
	if err != nil {
		return nil, err
	}
	out.ents = make(map[uint]*delegation.Entitlements, len(out.userIDs))
	for _, id := range out.userIDs {
		e := ents[id]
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
	// Narrowed by the rule the delegation preview follows
	// (services.NamespaceServedResources), so the two cannot differ.
	var served *services.ServedResources
	if u.restricted {
		if served, err = services.NamespaceServedResources(db, namespace); err != nil {
			return nil, err
		}
	}
	// Narrow keeps MCP servers (the preview shows them), but EntitlementsPB
	// does not carry them: the edges serve none, and UserEntitlements has
	// no field for them, so no edge is sent an MCP server ID.
	ents := make(map[uint]*pb.UserEntitlements, len(u.ents))
	for id, e := range u.ents {
		ents[id] = tokenbinding.EntitlementsPB(served.Narrow(e))
	}
	out := make([]*pb.TokenUserLink, 0, len(u.rows))
	for _, r := range u.rows {
		if r.Disabled {
			out = append(out, &pb.TokenUserLink{IssuerId: uint32(r.IssuerID), IssuerKey: r.IssuerKey, Subject: r.Subject, UserId: uint32(r.UserID), Disabled: true})
			continue
		}
		l := &pb.TokenUserLink{IssuerId: uint32(r.IssuerID), IssuerKey: r.IssuerKey, Subject: r.Subject, UserId: uint32(r.UserID),
			HasMemberApp: members[r.UserID], Entitlements: ents[r.UserID]}
		if r.DefaultProjectID != nil {
			l.DefaultProjectId = uint32(*r.DefaultProjectID)
		}
		if g := r.Groups; g != nil {
			l.Groups = &pb.TokenUserGroups{IssuerId: uint32(g.IssuerID), IssuedAt: g.IssuedAt}
			for _, id := range g.Groups {
				l.Groups.GroupIds = append(l.Groups.GroupIds, uint32(id))
			}
		}
		out = append(out, l)
	}
	return tokenbinding.UserLinks(out), nil
}

// usersWithMemberApp reports which of userIDs have a project member App a
// canonical namespace may serve (a global one or its own, not deleted).
func usersWithMemberApp(db *gorm.DB, namespace string, userIDs []uint) (map[uint]bool, error) {
	out := map[uint]bool{}
	for start := 0; start < len(userIDs); start += 500 {
		end := min(start+500, len(userIDs))
		var ids []uint
		if err := db.Model(&models.App{}).Distinct("user_id").
			// Not an App its project owns: its user_id records only its
			// creator (models.App.OwnerUserID).
			Where("managed_by_project = ? AND owner_type <> ? AND user_id IN ?", true, models.AppOwnerProject, userIDs[start:end]).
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
// and the agent Apps and the SPIFFE bindings when it carries them (agentCfgs
// and spiffe, their hashes).
type tokenBindingMsgKey struct{ namespace, from, to, agents, agentApps, agentCfgs, links, spiffe string }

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
	// agentCfgsHash is the hash of the agent Apps (TokenBindingTable.agents)
	// sent last.
	agentCfgsHash string
	// linksHash names the token user links sent last
	// (cachedTokenBindings.linksHash).
	linksHash string
	// spiffeHash is the hash of the SPIFFE bindings sent last.
	spiffeHash string
	// pushing: a push to this edge is still being sent (pushTokenBindings
	// sends at most one at a time per edge).
	pushing atomic.Bool
	// again: a push found the edge busy, so the sender sends once more
	// when its send returns, then the edge holds the latest table.
	again atomic.Bool
}

// liveTokenBindings reads the table of a canonical namespace
// (models.CanonicalNamespace, never ""): the approved bindings
// (approvedBindings) of token clients whose issuer is enabled. One whose App
// would not be served with its App key is marked Off: its client is refused,
// not unknown (znqr.428). Every replica pushes a change to its edges within
// about a second (tokenBindingsChanged), as fast as an App key is revoked.
// only, when given, limits the read to those clients.
func liveTokenBindings(db *gorm.DB, namespace string, only ...tokenbinding.Key) (tokenbinding.Table, error) {
	rows, err := approvedBindings(db, namespace, models.AppBindingTokenClient, func(q *gorm.DB) *gorm.DB {
		q = q.Joins("JOIN token_issuers ON token_issuers.id = app_token_bindings.issuer_id").Where("token_issuers.enabled = ?", true)
		if len(only) == 0 {
			return q
		}
		const byKey = "app_token_bindings.issuer_id = ? AND app_token_bindings.tenant_id = ? AND app_token_bindings.client_id = ?"
		match := db.Session(&gorm.Session{NewDB: true})
		for i, k := range only {
			if i == 0 {
				match = match.Where(byKey, k.IssuerID, k.TenantID, k.ClientID)
			} else {
				match = match.Or(byKey, k.IssuerID, k.TenantID, k.ClientID)
			}
		}
		return q.Where(match)
	})
	if err != nil {
		return nil, err
	}
	out := make(tokenbinding.Table, len(rows))
	for _, r := range rows {
		out[tokenbinding.Key{IssuerID: uint32(r.IssuerID), TenantID: r.TenantID, ClientID: r.ClientID}] = tokenbinding.Binding{AppID: uint32(r.State.AppID), Off: r.Off}
	}
	return out, nil
}

// liveSPIFFEBindings reads the SPIFFE bindings (approvedBindings) of a
// canonical namespace's served agent Apps whose trust domain is enabled,
// sorted (TokenBindingTable.spiffe_bindings, TAS-84 znqr.401). A switched off
// agent is in the stream's suspended list, which refuses its SPIFFE ID as
// agent_suspended (znqr.428). agents is the
// namespace's agent Apps with their bindings: without a SPIFFE binding among
// them nothing is read.
func liveSPIFFEBindings(db *gorm.DB, namespace string, agents []*pb.AgentAppConfig) ([]*pb.SPIFFEBinding, error) {
	if !slices.ContainsFunc(agents, func(a *pb.AgentAppConfig) bool {
		return slices.ContainsFunc(a.Bindings, func(b *pb.AgentBindingConfig) bool { return b.Kind == models.AppBindingSPIFFE })
	}) {
		return nil, nil
	}
	var names []string
	if err := db.Model(&models.SPIFFETrustDomain{}).Where("enabled = ?", true).Pluck("trust_domain", &names).Error; err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	// A workload authenticates only as an agent App.
	rows, err := approvedBindings(db, namespace, models.AppBindingSPIFFE, func(q *gorm.DB) *gorm.DB {
		return q.Where("apps.kind = ?", models.AppKindAgent)
	})
	if err != nil {
		return nil, err
	}
	out := make([]*pb.SPIFFEBinding, 0, len(rows))
	for _, r := range rows {
		if domain, ok := tokenauth.ParseSPIFFEID(r.ClientID); ok && !r.Off && slices.Contains(names, domain) {
			out = append(out, &pb.SPIFFEBinding{SpiffeId: r.ClientID, AppId: uint32(r.State.AppID)})
		}
	}
	return tokenbinding.SPIFFEBindings(out), nil
}

// approvedBinding is a binding approvedBindings found; Off when its App is
// not served (appServed).
type approvedBinding struct {
	IssuerID uint
	TenantID string
	ClientID string
	State    appState `gorm:"embedded"`
	Off      bool     `gorm:"-"`
}

// approvedBindings reads the approved bindings of kind of the Apps a
// canonical namespace's edges may serve, global Apps and the namespace's own,
// that are not deleted.
// As in snapshot_guardrail_exceptions, the default namespace also matches
// Apps whose namespace is 'default'.
// narrow adds to the query.
func approvedBindings(db *gorm.DB, namespace, kind string, narrow func(*gorm.DB) *gorm.DB) ([]approvedBinding, error) {
	var rows []approvedBinding
	q := narrow(joinAppOwner(db.Model(&models.AppTokenBinding{}).
		Joins("JOIN apps ON apps.id = app_token_bindings.app_id AND apps.deleted_at IS NULL")).
		Where("app_token_bindings.kind = ? AND app_token_bindings.approval_status = ?", kind, models.TokenBindingApproved).
		Where("(apps.namespace = '' OR apps.namespace = ?)", namespace))
	if err := q.Select("app_token_bindings.issuer_id", "app_token_bindings.tenant_id", "app_token_bindings.client_id",
		appStateColumns).Scan(&rows).Error; err != nil {
		return nil, err
	}
	states := make([]appState, len(rows))
	for i, r := range rows {
		states[i] = r.State
	}
	served, err := appServed(db, states)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Off = !served(rows[i].State)
	}
	return rows, nil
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
	if full || tb.sent == nil || tb.agentCfgsHash != "" && state.agentCfgsHash == "" {
		// The last: the namespace is no longer sent its agent Apps (it lost
		// its license). A delta without them means unchanged; only a full
		// table without them says so.
		key.from = "" // the full table
	} else if tb.hash == hash && tb.agentHash == state.agentHash && tb.agentAppsHash == state.agentAppsHash && tb.linksHash == state.linksHash() &&
		tb.agentCfgsHash == state.agentCfgsHash && tb.spiffeHash == state.spiffeHash {
		return nil
	}
	// The user links go whole, in a full table and in a delta when they
	// changed since those sent last.
	if key.from == "" || tb.linksHash != state.linksHash() {
		key.links = state.linksHash()
	}
	// So do the agent Apps; none are sent when their hash is "".
	if key.from == "" || tb.agentCfgsHash != state.agentCfgsHash {
		key.agentCfgs = state.agentCfgsHash
	}
	// And the SPIFFE bindings, also when there are none.
	if key.from == "" || tb.spiffeHash != state.spiffeHash {
		key.spiffe = state.spiffeHash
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
		m.ReadAt = readAtProto(state.readAt)
		m.SuspendedAgentApps, m.AgentStatusSet = state.agents, true
		m.AgentApps, m.AgentAppsSet = state.agentApps, true
		if key.links != "" {
			m.UserLinks, m.UserLinksSet, m.EntitlementsSet = state.links, true, true
		}
		if key.agentCfgs != "" {
			m.Agents, m.AgentsSet = state.agentCfgs, true
		}
		if key.spiffe != "" {
			m.SpiffeBindings = &pb.SPIFFEBindings{Bindings: state.spiffe}
		}
		return m
	})
	if err := stream.Send(&pb.ControlMessage{Message: &pb.ControlMessage_TokenBindings{TokenBindings: msg}}); err != nil {
		// Unknown to us now: the next send is in full.
		tb.sent, tb.hash, tb.agentHash, tb.agentAppsHash, tb.linksHash, tb.agentCfgsHash, tb.spiffeHash = nil, "", "", "", "", "", ""
		return err
	}
	tb.sent, tb.hash, tb.agentHash, tb.agentAppsHash, tb.linksHash, tb.agentCfgsHash, tb.spiffeHash = table, hash, state.agentHash, state.agentAppsHash, state.linksHash(), state.agentCfgsHash, state.spiffeHash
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

// agentsHash is the hash of a namespace's agent Apps for a heartbeat
// response (cached); "" when they are not sent to it or cannot be read (the
// edge then keeps what it holds).
func (s *ControlServer) agentsHash(namespace string) string {
	e, err := s.namespaceTokenState(namespace)
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the agent Apps for a heartbeat")
		return ""
	}
	return e.agentCfgsHash
}

// spiffeBindingsHash is the hash of a namespace's live SPIFFE bindings for a
// heartbeat response (cached); "" when they cannot be read (the edge then
// keeps what it holds).
func (s *ControlServer) spiffeBindingsHash(namespace string) string {
	e, err := s.namespaceTokenState(namespace)
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the SPIFFE bindings for a heartbeat")
		return ""
	}
	return e.spiffeHash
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

// userGroupsHash is the hash of the groups a namespace's token user links
// carry for a heartbeat response (cached); "" when they cannot be read.
func (s *ControlServer) userGroupsHash(namespace string) string {
	e, err := s.namespaceTokenState(namespace)
	if err != nil {
		logger.Log.Warn().Err(err).Str("namespace", namespace).Msg("Failed to read the token users' groups for a heartbeat")
		return ""
	}
	return e.groupsHash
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
	s.scheduleTokenBindingsPush()
}

// userLinksChanged is tokenBindingsChanged for a change of the users'
// entitlements (a group, its members or catalogues, a catalogue's
// contents, an admin flag): only the token user links are read again. No
// table depends on them: the tables follow Apps, credentials, issuers and
// users' disabled flags, each with its own event (tokenBindingTopics).
func (s *ControlServer) userLinksChanged() {
	s.tokenBindingTables.invalidateUsers()
	s.scheduleTokenBindingsPush()
}

// scheduleTokenBindingsPush schedules a push of the tables to this
// replica's edges, once per tokenBindingsDebounce: a burst of changes is
// one push, and one read.
func (s *ControlServer) scheduleTokenBindingsPush() {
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
	s.userLinksChanged()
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
		s.userLinksChanged()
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
