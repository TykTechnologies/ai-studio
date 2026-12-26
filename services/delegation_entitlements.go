package services

import (
	"context"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Delegation entitlements (TAS-84 znqr.25, contract section 5): what each
// user's groups entitle the user to, as resource ids, for the delegation
// policy. They are what group_access.GetUserEntitlements reads (groups →
// catalogues → resources), plus the routers of the LLM catalogues and the
// MCP servers of the tool catalogues, read as ids in a few queries for many
// users at once: the hub sends every linked user's to its edges, and the
// Studio gateway and the preview read one user's.
//
// Without group filtering (Community Edition) every user is unrestricted.

// entitlementsBatch bounds the user ids of one query.
const entitlementsBatch = 500

// entitlementJoin is one kind of resource a group reaches: the join from
// the group to the catalogue (its table and catalogue column), the
// catalogue table, and the join from the catalogue to the resource (its
// table, catalogue column and resource column).
type entitlementJoin struct {
	groupJoin, groupCatalogueCol string
	catalogues                   string
	itemJoin, itemCatalogueCol   string
	itemCol                      string
	list                         func(*delegation.Entitlements) *[]uint
}

var entitlementJoins = []entitlementJoin{
	{"group_catalogues", "catalogue_id", "catalogues", "catalogue_llms", "catalogue_id", "llm_id",
		func(e *delegation.Entitlements) *[]uint { return &e.LLMs }},
	{"group_catalogues", "catalogue_id", "catalogues", "catalogue_model_routers", "catalogue_id", "model_router_id",
		func(e *delegation.Entitlements) *[]uint { return &e.ModelRouters }},
	{"group_catalogues", "catalogue_id", "catalogues", "catalogue_semantic_routers", "catalogue_id", "semantic_router_id",
		func(e *delegation.Entitlements) *[]uint { return &e.SemanticRouters }},
	{"group_datacatalogues", "data_catalogue_id", "data_catalogues", "data_catalogue_data_sources", "data_catalogue_id", "datasource_id",
		func(e *delegation.Entitlements) *[]uint { return &e.Datasources }},
	{"group_toolcatalogues", "tool_catalogue_id", "tool_catalogues", "tool_catalogue_tools", "tool_catalogue_id", "tool_id",
		func(e *delegation.Entitlements) *[]uint { return &e.Tools }},
	{"group_toolcatalogues", "tool_catalogue_id", "tool_catalogues", "tool_catalogue_mcp_servers", "tool_catalogue_id", "mcp_server_id",
		func(e *delegation.Entitlements) *[]uint { return &e.MCPServers }},
}

// DelegationEntitlements returns the entitlements of each of userIDs,
// normalized. Every id has an entry: a user in no group (or not found) is
// entitled to nothing, unless group filtering is off. An admin is
// unrestricted.
func DelegationEntitlements(db *gorm.DB, userIDs []uint) (map[uint]*delegation.Entitlements, error) {
	return delegationEntitlements(db, userIDs, group_access.IsFilteringEnabled())
}

// delegationEntitlements is DelegationEntitlements with group filtering on
// or off.
func delegationEntitlements(db *gorm.DB, userIDs []uint, filtering bool) (map[uint]*delegation.Entitlements, error) {
	out := make(map[uint]*delegation.Entitlements, len(userIDs))
	unrestricted := !filtering
	for _, id := range userIDs {
		if unrestricted {
			out[id] = delegation.Unrestricted()
		} else {
			out[id] = &delegation.Entitlements{}
		}
	}
	if unrestricted || len(userIDs) == 0 {
		return out, nil
	}
	for start := 0; start < len(userIDs); start += entitlementsBatch {
		end := min(start+entitlementsBatch, len(userIDs))
		batch := userIDs[start:end]
		// Admins are unrestricted, as Studio treats them where a user
		// uses a resource (UserEntitlements.HasToolAccess and the like):
		// one rule. The agent App's grants still bound them.
		var admins []uint
		if err := db.Model(&models.User{}).Where("id IN ? AND is_admin = ?", batch, true).Pluck("id", &admins).Error; err != nil {
			return nil, err
		}
		for _, id := range admins {
			out[id] = delegation.Unrestricted()
		}
		for _, j := range entitlementJoins {
			var rows []struct {
				UserID uint
				ItemID uint
			}
			// Soft-deleted groups and catalogues entitle to nothing, as
			// GetUserEntitlements's preloads skip them.
			if err := db.Table("user_groups").
				Select("DISTINCT user_groups.user_id AS user_id, items."+j.itemCol+" AS item_id").
				Joins("JOIN groups ON groups.id = user_groups.group_id AND groups.deleted_at IS NULL").
				Joins("JOIN "+j.groupJoin+" gc ON gc.group_id = user_groups.group_id").
				Joins("JOIN "+j.catalogues+" cat ON cat.id = gc."+j.groupCatalogueCol+" AND cat.deleted_at IS NULL").
				Joins("JOIN "+j.itemJoin+" items ON items."+j.itemCatalogueCol+" = cat.id").
				Where("user_groups.user_id IN ?", batch).
				Scan(&rows).Error; err != nil {
				return nil, err
			}
			for _, r := range rows {
				if e := out[r.UserID]; e != nil && !e.Unrestricted {
					l := j.list(e)
					*l = append(*l, r.ItemID)
				}
			}
		}
	}
	for _, e := range out {
		e.Normalize()
	}
	return out, nil
}

// UserDelegationEntitlements returns one user's entitlements.
func UserDelegationEntitlements(db *gorm.DB, userID uint) (*delegation.Entitlements, error) {
	m, err := DelegationEntitlements(db, []uint{userID})
	if err != nil {
		return nil, err
	}
	return m[userID], nil
}

// UserEntitlementsSource gives the gateway a user's entitlements, for a
// request narrowed to them (authidentity.Identity.Delegated). The proxy
// asks its service for it; a service without it refuses such requests.
type UserEntitlementsSource interface {
	// UserEntitlements returns the user's entitlements; nil with no error
	// when the user has none known here (refused like no entitlements).
	UserEntitlements(ctx context.Context, userID uint) (*delegation.Entitlements, error)
}

// UserEntitlements is UserEntitlementsSource for Studio's gateway, read
// from the database.
func (s *Service) UserEntitlements(_ context.Context, userID uint) (*delegation.Entitlements, error) {
	return UserDelegationEntitlements(s.DB, userID)
}

// GrantedResources lists what app is granted, for the delegation preview:
// its LLMs, Model and Semantic Routers, data sources, tools and MCP
// servers, from the associations Get preloads.
func GrantedResources(app *models.App) []delegation.Resource {
	var out []delegation.Resource
	for _, l := range app.LLMs {
		out = append(out, delegation.Resource{Kind: delegation.KindLLM, ID: l.ID, Name: l.Name})
	}
	for _, r := range app.ModelRouters {
		out = append(out, delegation.Resource{Kind: delegation.KindModelRouter, ID: r.ID, Name: r.Name})
	}
	for _, r := range app.SemanticRouters {
		out = append(out, delegation.Resource{Kind: delegation.KindSemanticRouter, ID: r.ID, Name: r.Name})
	}
	for _, d := range app.Datasources {
		out = append(out, delegation.Resource{Kind: delegation.KindDatasource, ID: d.ID, Name: d.Name})
	}
	for _, t := range app.Tools {
		out = append(out, delegation.Resource{Kind: delegation.KindTool, ID: t.ID, Name: t.Name})
	}
	for _, m := range app.MCPServers {
		out = append(out, delegation.Resource{Kind: delegation.KindMCPServer, ID: m.ID, Name: m.Name})
	}
	return out
}

// EffectivePermissions is the delegation preview of an App for a user
// (TAS-84 znqr.25): what an agent of the App acting for the user may
// reach.
type EffectivePermissions struct {
	AppID  uint `json:"app_id"`
	UserID uint `json:"user_id"`
	// Unrestricted: no group filtering (Community Edition), or the user is
	// an admin (Admin); the App's grants apply as they are.
	Unrestricted bool `json:"unrestricted"`
	// Admin: the user is an admin, unrestricted whatever their groups.
	Admin bool `json:"admin"`
	// Linked: the user has a token identity an edge can resolve, by the
	// rule the links sent to edges follow (EdgeTokenUserLinks), and the
	// App's namespace is licensed (its edges are sent links at all). A
	// Microgateway refuses an agent token for a user without one
	// (subject_not_provisioned) whatever the permissions.
	Linked bool `json:"linked"`
	// AgentOff is why every call of the agent is refused (agent_suspended),
	// whatever the permissions: it is "suspended" or "revoked", or its App
	// ("app_off"), its key ("key_off") or its owner ("owner_disabled") is
	// switched off. Empty while the agent is served.
	AgentOff    string                  `json:"agent_off,omitempty"`
	Permissions []delegation.Permission `json:"permissions"`
}

// AppEffectivePermissions previews the delegation policy for app (with
// its grants loaded) acting for userID.
func (s *Service) AppEffectivePermissions(app *models.App, userID uint) (*EffectivePermissions, error) {
	e, err := UserDelegationEntitlements(s.DB, userID)
	if err != nil {
		return nil, err
	}
	var user models.User
	if err := s.DB.Select("id", "is_admin").First(&user, userID).Error; err != nil {
		return nil, err
	}
	// Narrowed as the edges serving the App's namespace narrow the links
	// they are sent. Conservative for a global App: every namespace's
	// edges serve it, each narrowing to the global resources and its own,
	// so one preview cannot be exact for all; narrowed to the global
	// resources alone, it may understate what an edge of a namespace
	// allows, but never promises what an edge refuses.
	if !e.Unrestricted {
		served, err := NamespaceServedResources(s.DB, app.Namespace)
		if err != nil {
			return nil, err
		}
		e = served.Narrow(e)
	}
	links, err := EdgeTokenUserLinks(s.DB, userID)
	if err != nil {
		return nil, err
	}
	// The edges of an unlicensed namespace are sent no links (nor any
	// configuration), so none of them resolves the user. A disabled user is
	// refused by all of them.
	linked := slices.ContainsFunc(links, func(l EdgeTokenUserLink) bool { return !l.Disabled }) &&
		s.EntitlementsService().IsNamespaceLicensed(s.DB, models.CanonicalNamespace(app.Namespace))
	off, err := appNotServed(s.DB, app.ID)
	if err != nil {
		return nil, err
	}
	perms := delegation.Preview(GrantedResources(app), e)
	// The first reason the gateway refuses a call for.
	switch {
	case off != "":
		delegation.Refuse(perms, delegation.ReasonAgentSuspended)
	case !linked:
		delegation.Refuse(perms, delegation.ReasonNotProvisioned)
	}
	return &EffectivePermissions{AppID: app.ID, UserID: userID, Unrestricted: e.Unrestricted, Admin: user.IsAdmin, Linked: linked,
		AgentOff: off, Permissions: perms}, nil
}

// EdgeTokenUserLink is a user's token identity as the control plane sends
// it to edges (TokenUserLink): the issuer, the key the link was made
// under, the verified subject, the user and their default project.
type EdgeTokenUserLink struct {
	IssuerID         uint
	IssuerKey        string
	Subject          string
	UserID           uint
	DefaultProjectID *uint
	// Groups is the last token the user's groups followed; nil when none
	// has (models.UserTokenGroups).
	Groups *models.UserTokenGroups
	// Disabled: the user is disabled. An edge refuses the subject's tokens.
	Disabled bool
}

// EdgeTokenUserLinks returns the token identities an edge can resolve, of
// the users userIDs (every user when none are given). This is the one
// eligibility rule, used both for the links sent to edges and for the
// delegation preview's linked flag, so the two cannot differ. A link is
// eligible when its issuer is enabled, it was made under the issuer's
// current link key (a rotated issuer URL, subject claim or adapter leaves
// older links unresolvable), and its user is not deleted and not a service
// account; a disabled user's link is marked, not left out (znqr.427). Edges
// of a namespace whose license does not cover token bindings receive none.
func EdgeTokenUserLinks(db *gorm.DB, userIDs ...uint) ([]EdgeTokenUserLink, error) {
	q := db.Model(&models.UserExternalIdentity{}).
		Joins("JOIN users ON users.id = user_external_identities.user_id AND users.deleted_at IS NULL").
		Joins("JOIN token_issuers ON token_issuers.id = user_external_identities.issuer_id").
		Where("token_issuers.enabled = ? AND users.account_type <> ?", true, models.AccountTypeService)
	if len(userIDs) > 0 {
		q = q.Where("user_external_identities.user_id IN ?", userIDs)
	}
	var rows []struct {
		IssuerID         uint
		IssuerKey        string
		Subject          string
		UserID           uint
		DefaultProjectID *uint
		Disabled         bool
	}
	if err := q.Select("user_external_identities.issuer_id", "user_external_identities.issuer_key", "user_external_identities.subject",
		"user_external_identities.user_id", "users.default_project_id", "users.disabled").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	var issuers []models.TokenIssuer
	if err := db.Where("enabled = ?", true).Find(&issuers).Error; err != nil {
		return nil, err
	}
	keys := make(map[uint]string, len(issuers))
	for i := range issuers {
		keys[issuers[i].ID] = issuers[i].LinkKey()
	}
	groups, err := userTokenGroups(db, userIDs)
	if err != nil {
		return nil, err
	}
	out := make([]EdgeTokenUserLink, 0, len(rows))
	for _, r := range rows {
		if k := keys[r.IssuerID]; k != "" && k == r.IssuerKey {
			out = append(out, EdgeTokenUserLink{IssuerID: r.IssuerID, IssuerKey: r.IssuerKey, Subject: r.Subject,
				UserID: r.UserID, DefaultProjectID: r.DefaultProjectID, Groups: groups[r.UserID], Disabled: r.Disabled})
		}
	}
	return out, nil
}

// userTokenGroups reads the last tokens the groups of userIDs (every user
// when none are given) followed, by user.
func userTokenGroups(db *gorm.DB, userIDs []uint) (map[uint]*models.UserTokenGroups, error) {
	q := db.Model(&models.UserTokenGroups{})
	if len(userIDs) > 0 {
		q = q.Where("user_id IN ?", userIDs)
	}
	var rows []models.UserTokenGroups
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uint]*models.UserTokenGroups, len(rows))
	for i := range rows {
		out[rows[i].UserID] = &rows[i]
	}
	return out, nil
}

// ServedResources is the IDs of the resources a namespace's edges serve,
// by kind: the global ones and the namespace's own (NamespaceServedResources).
type ServedResources struct {
	llms, datasources, tools, modelRouters, semanticRouters map[uint]bool
}

// NamespaceServedResources is the resources the edges of a canonical
// namespace serve: global ones (the empty namespace) and the namespace's
// own; for the empty namespace, the global ones alone. It matches as for the
// namespace's bindings and member Apps. It is the one rule for narrowing a
// user's entitlements per namespace, used both for the links sent to edges
// and for the delegation preview.
func NamespaceServedResources(db *gorm.DB, namespace string) (*ServedResources, error) {
	ids := func(model any) (map[uint]bool, error) {
		var list []uint
		if err := db.Model(model).Where("(namespace = '' OR namespace = ?)", namespace).Pluck("id", &list).Error; err != nil {
			return nil, err
		}
		out := make(map[uint]bool, len(list))
		for _, id := range list {
			out[id] = true
		}
		return out, nil
	}
	out := &ServedResources{}
	for _, k := range []struct {
		model any
		into  *map[uint]bool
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

// Narrow is e with only the resources r serves. nil stays nil (entitled to
// nothing), an unrestricted user stays so, and a nil r narrows nothing.
// MCP servers are kept: the gateway does not serve them.
func (r *ServedResources) Narrow(e *delegation.Entitlements) *delegation.Entitlements {
	if r == nil || e == nil || e.Unrestricted {
		return e
	}
	keep := func(ids []uint, served map[uint]bool) []uint {
		var out []uint
		for _, id := range ids {
			if served[id] {
				out = append(out, id)
			}
		}
		return out
	}
	return &delegation.Entitlements{
		LLMs:            keep(e.LLMs, r.llms),
		Datasources:     keep(e.Datasources, r.datasources),
		Tools:           keep(e.Tools, r.tools),
		ModelRouters:    keep(e.ModelRouters, r.modelRouters),
		SemanticRouters: keep(e.SemanticRouters, r.semanticRouters),
		MCPServers:      e.MCPServers,
	}
}
