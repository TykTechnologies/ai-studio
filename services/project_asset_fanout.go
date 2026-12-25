package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Asset fan-out (DESIGN D6, section 6): a project's asset change reaches
// every member App in the projects service's transaction, and waits for an
// administrator's push to reach edges.

// memberAppJoins are the App join tables an asset set replaces, with the
// asset column and the ids of the set for each.
func memberAppJoins(set memberAppAssets) []struct {
	table, column string
	ids           []uint
} {
	return []struct {
		table, column string
		ids           []uint
	}{
		{"app_llms", "llm_id", set.llms},
		{"app_tools", "tool_id", set.tools},
		{"app_datasources", "datasource_id", set.datasources},
		{"app_mcp_servers", "mcp_server_id", set.mcpServers},
		{"app_model_routers", "model_router_id", set.modelRouters},
		{"app_semantic_routers", "semantic_router_id", set.semanticRouters},
	}
}

// memberAppPluginSet is one plugin resource type of the set, resolved.
type memberAppPluginSet struct {
	typeID    uint
	instances []string
	details   map[string]instanceDetail
}

// ApplyMemberAppAssets gives every listed member App exactly the asset set
// (without its chat-only tools), through tx (projects.MemberApps). The set was validated as the project's
// (Deps.ValidateAssets); here every asset must still exist. The join rows
// are replaced directly rather than through UpdateApp, whose writes do not
// take a transaction, so one failure leaves every App as it was. An
// attested guardrail capability is cleared, as any change to an App's
// resources by someone other than a full administrator clears it.
func (s *Service) ApplyMemberAppAssets(ctx context.Context, tx *gorm.DB, appIDs []uint, assets []projects.Asset, actorID uint) (func(), error) {
	ids := uniqueUintIDs(appIDs)
	if len(ids) == 0 {
		return func() {}, nil
	}
	set, err := splitMemberAppAssets(assets)
	if err != nil {
		return nil, err
	}
	if err := set.requireLive(tx, projects.ErrValidation); err != nil {
		return nil, err
	}
	granted, err := withoutChatOnly(tx, set)
	if err != nil {
		return nil, err
	}
	plugins := make([]memberAppPluginSet, 0, len(set.plugins))
	for _, pr := range set.plugins {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(pr.PluginID, pr.ResourceTypeSlug)
		if err != nil {
			return nil, fmt.Errorf("%w: unknown resource type %s of plugin %d", projects.ErrValidation, pr.ResourceTypeSlug, pr.PluginID)
		}
		plugins = append(plugins, memberAppPluginSet{typeID: prt.ID, instances: pr.InstanceIDs,
			details: s.fetchInstanceDetails(prt.PluginID, prt.Slug, pr.InstanceIDs)})
	}

	var apps []models.App
	if err := tx.Select("id", "user_id", "guardrail_capability").
		Where("id IN ? AND managed_by_project = ?", ids, true).Find(&apps).Error; err != nil {
		return nil, err
	}
	if len(apps) != len(ids) {
		return nil, fmt.Errorf("%w: %d of %d Apps are not live member Apps", projects.ErrConflict, len(ids)-len(apps), len(ids))
	}

	for _, j := range memberAppJoins(granted) {
		if err := tx.Exec("DELETE FROM "+j.table+" WHERE app_id IN ?", ids).Error; err != nil {
			return nil, fmt.Errorf("asset fan-out: clear %s: %w", j.table, err)
		}
		want := uniqueUintIDs(j.ids)
		if len(want) == 0 {
			continue
		}
		rows := make([]map[string]interface{}, 0, len(ids)*len(want))
		for _, appID := range ids {
			for _, assetID := range want {
				rows = append(rows, map[string]interface{}{"app_id": appID, j.column: assetID})
			}
		}
		if err := tx.Table(j.table).CreateInBatches(rows, 200).Error; err != nil {
			return nil, fmt.Errorf("asset fan-out: write %s: %w", j.table, err)
		}
	}
	if err := tx.Unscoped().Where("app_id IN ?", ids).Delete(&models.AppPluginResource{}).Error; err != nil {
		return nil, fmt.Errorf("asset fan-out: clear plugin resources: %w", err)
	}
	var resources []models.AppPluginResource
	for _, appID := range ids {
		for _, p := range plugins {
			for _, inst := range p.instances {
				r := models.AppPluginResource{AppID: appID, PluginResourceTypeID: p.typeID, InstanceID: inst}
				if d, ok := p.details[inst]; ok {
					r.InstanceName, r.InstancePrivacyScore, r.InstanceMetadata = d.Name, d.PrivacyScore, d.Metadata
				}
				resources = append(resources, r)
			}
		}
	}
	if len(resources) > 0 {
		if err := tx.CreateInBatches(&resources, 200).Error; err != nil {
			return nil, fmt.Errorf("asset fan-out: write plugin resources: %w", err)
		}
	}

	return s.memberAppsChanged(ctx, tx, apps, actorID, len(plugins) > 0)
}

// memberAppsChanged marks member Apps whose assets changed in tx (apps with
// id, user_id and guardrail_capability loaded) and returns what must wait
// for the commit.
func (s *Service) memberAppsChanged(ctx context.Context, tx *gorm.DB, apps []models.App, actorID uint, pluginResources bool) (func(), error) {
	ids := make([]uint, 0, len(apps))
	for _, a := range apps {
		ids = append(ids, a.ID)
	}
	now := time.Now()
	// updated_at puts the Apps in pending changes (and on edges as Pending
	// once the snapshot is recomputed). UpdateColumn: no hooks, no
	// guarded-column writes.
	if err := tx.Model(&models.App{}).Where("id IN ?", ids).UpdateColumn("updated_at", now).Error; err != nil {
		return nil, err
	}
	var attested []uint
	for _, a := range apps {
		if a.GuardrailCapability != "" {
			attested = append(attested, a.ID)
		}
	}
	var by *uint
	if actorID != 0 {
		by = &actorID
	}
	if len(attested) > 0 {
		// Made visible (reset_by/at set) whatever the guardrails: unknown
		// here, and better shown than lost (resetGuardrailCapability).
		if err := tx.Model(&models.App{}).Where("id IN ? AND guardrail_capability <> ''", attested).
			UpdateColumns(map[string]interface{}{
				"guardrail_capability":          "",
				"guardrail_capability_reset_by": by,
				"guardrail_capability_reset_at": now,
			}).Error; err != nil {
			return nil, err
		}
	}

	return func() {
		defer s.syncAppMCPGrantsIn(ctx, ids...)
		for _, id := range attested {
			s.GuardrailExceptionSource().forget(id)
			s.notifyGuardrailCapabilityReset(id, by)
		}
		for _, a := range apps {
			if s.SystemEvents != nil {
				if app, err := s.GetAppByID(a.ID); err == nil {
					s.SystemEvents.EmitAppUpdated(app, a.ID, actorID)
				}
				if pluginResources {
					s.SystemEvents.EmitAppPluginResourcesChanged(a.ID, a.UserID)
				}
			}
		}
	}, nil
}

// syncMemberAppTool brings the member Apps of the projects holding a tool in
// line with its access methods, after a change to them: a tool that became
// chat only leaves the Apps, and one that got REST or MCP access joins them if
// the project's set still passes ValidateProjectAssets, as for a new member.
// It changes only Apps that are out of line, so it may be called after any
// tool update. Removed members' Apps are brought up to date by a rejoin.
func (s *Service) syncMemberAppTool(ctx context.Context, toolID, actorID uint) error {
	apps, grant, err := memberAppsOutOfLine(s.DB.WithContext(ctx), toolID)
	if err != nil || len(apps) == 0 {
		return err
	}
	var errs []error
	done := map[uint]bool{}
	for _, a := range apps {
		if a.ProjectID == nil || done[*a.ProjectID] {
			continue
		}
		done[*a.ProjectID] = true
		if err := s.syncProjectTool(ctx, *a.ProjectID, toolID, grant, actorID); err != nil {
			errs = append(errs, fmt.Errorf("project %d: %w", *a.ProjectID, err))
		}
	}
	return errors.Join(errs...)
}

// memberAppsOutOfLine lists the live member Apps of projects (none: every
// project holding the tool) that hold a tool no App can hold, or lack one
// they should have, by the tool's stored access. One query for the Apps,
// whatever the number of projects: it runs on every tool update.
func memberAppsOutOfLine(tx *gorm.DB, toolID uint, projectIDs ...uint) (apps []models.App, grant bool, err error) {
	var tool models.Tool
	if err := tx.Select("id", "tool_type", "rest_access_disabled", "mcp_access_disabled").First(&tool, toolID).Error; err != nil {
		return nil, false, err
	}
	grant = tool.AppGrantable()
	has := "EXISTS (SELECT 1 FROM app_tools WHERE app_tools.app_id = apps.id AND app_tools.tool_id = ?)"
	if grant {
		has = "NOT " + has
	}
	held := tx.Model(&models.ProjectAsset{}).Select("project_id").
		Where("asset_type = ? AND asset_id = ?", models.ProjectAssetTool, strconv.FormatUint(uint64(toolID), 10))
	if len(projectIDs) > 0 {
		held = held.Where("project_id IN ?", projectIDs)
	}
	err = tx.Select("id", "user_id", "project_id", "guardrail_capability").
		Where("managed_by_project = ? AND id IN (?)", true,
			tx.Model(&models.ProjectMember{}).Select("app_id").
				Where("project_id IN (?) AND status <> ? AND app_id IS NOT NULL", held, models.ProjectMemberRemoved)).
		Where(has, toolID).Order("project_id, id").Find(&apps).Error
	return apps, grant, err
}

// memberAssets is what a new member of a project would get: its assets
// without those member Apps leave out, and without deleted ones (no name),
// which the project keeps.
func memberAssets(db *gorm.DB, projectID uint) (workspaceID uint, set []projects.Asset, err error) {
	var p models.Project
	if err := db.Select("id", "workspace_id").First(&p, projectID).Error; err != nil {
		return 0, nil, err
	}
	sets, err := projects.ReadAssets(db, []uint{projectID})
	if err != nil {
		return 0, nil, err
	}
	for _, a := range sets[projectID] {
		if a.LeftOut == "" && a.Name != "" {
			set = append(set, a)
		}
	}
	return p.WorkspaceID, set, nil
}

// validateMemberAssets runs ValidateProjectAssets on memberAssets. It may ask
// a plugin, so it is not for a transaction.
func (s *Service) validateMemberAssets(ctx context.Context, projectID uint) error {
	workspaceID, set, err := memberAssets(s.DB.WithContext(ctx), projectID)
	if err != nil {
		return err
	}
	return s.ValidateProjectAssets(ctx, workspaceID, set)
}

// revalidateMemberAssets repeats, in tx, what validateMemberAssets checks in
// the database, for what changed since. The plugin resources, which only
// their plugins can check, are left to it.
func revalidateMemberAssets(ctx context.Context, tx *gorm.DB, projectID uint) error {
	workspaceID, set, err := memberAssets(tx, projectID)
	if err != nil {
		return err
	}
	set = slices.DeleteFunc(set, func(a projects.Asset) bool { return a.Type == models.ProjectAssetPluginResource })
	// A Service of the transaction alone: every read of the check is in it,
	// and there is no plugin manager to call.
	return (&Service{DB: tx}).ValidateProjectAssets(ctx, workspaceID, set)
}

// syncProjectTool is syncMemberAppTool for one project. mayGrant: the tool was
// found to be one that Apps can hold.
func (s *Service) syncProjectTool(ctx context.Context, projectID, toolID uint, mayGrant bool, actorID uint) error {
	// The tool may have changed in other ways too (a higher privacy score):
	// existing members get what a new member would. Before the transaction, as
	// an asset change does it: the check may ask a plugin.
	if mayGrant {
		if err := s.validateMemberAssets(ctx, projectID); err != nil {
			return fmt.Errorf("its member Apps do not get the tool: %w", err)
		}
	}
	after := func() {}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The lock an asset change takes: the tool may leave the project
		// meanwhile, and its access is read under the lock.
		lock := func(strength string) *gorm.DB {
			q := tx.Select("id")
			if tx.Dialector.Name() == "postgres" {
				q = q.Clauses(clause.Locking{Strength: strength})
			}
			return q
		}
		var p models.Project
		if err := lock("UPDATE").First(&p, projectID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}
		// Nor does the tool change (its access, its privacy score) before the
		// grant is written.
		if err := lock("SHARE").First(&models.Tool{}, toolID).Error; err != nil {
			return err
		}
		apps, grant, err := memberAppsOutOfLine(tx, toolID, projectID)
		if err != nil || len(apps) == 0 {
			return err
		}
		if grant && !mayGrant {
			// Turned on since the check: that update's own call follows.
			return nil
		}
		if grant {
			if err := revalidateMemberAssets(ctx, tx, projectID); err != nil {
				return fmt.Errorf("its member Apps do not get the tool: %w", err)
			}
		}
		ids := make([]uint, 0, len(apps))
		rows := make([]map[string]interface{}, 0, len(apps))
		for _, a := range apps {
			ids = append(ids, a.ID)
			rows = append(rows, map[string]interface{}{"app_id": a.ID, "tool_id": toolID})
		}
		if grant {
			err = tx.Table("app_tools").Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 200).Error
		} else {
			err = tx.Exec("DELETE FROM app_tools WHERE tool_id = ? AND app_id IN ?", toolID, ids).Error
		}
		if err != nil {
			return err
		}
		after, err = s.memberAppsChanged(ctx, tx, apps, actorID, false)
		return err
	})
	if err != nil {
		return err
	}
	after()
	return nil
}

// ToolUpdated follows a stored tool update into the member Apps. The update
// stands if it fails: a gateway refuses a chat-only tool whatever the App
// lists, and the next tool update or member sync tries again. A member that
// joins while the tool changes may get the App of the access read before it:
// the next update or sync brings it in line as well.
func (s *Service) ToolUpdated(ctx context.Context, toolID, actorID uint) {
	err := s.SyncMCPGrantsOnce(context.WithoutCancel(ctx), func(ctx context.Context) error {
		return s.syncMemberAppTool(ctx, toolID, actorID)
	})
	if err != nil {
		logger.Warn(fmt.Sprintf("projects: member Apps do not follow the access change of tool %d: %v", toolID, err))
	}
}

// edgeNamespaces lists the canonical namespaces of the registered edges.
func (s *Service) edgeNamespaces() ([]string, error) {
	var stored []string
	if err := s.DB.Model(&models.EdgeInstance{}).Distinct("namespace").Pluck("namespace", &stored).Error; err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(stored))
	for _, ns := range stored {
		if ns = models.CanonicalNamespace(ns); !seen[ns] {
			seen[ns] = true
			out = append(out, ns)
		}
	}
	sort.Strings(out)
	return out, nil
}

// appReach is the edge namespaces an App with namespace ns reaches: every
// one for a global App, as the configuration snapshot ships it.
func appReach(ns string, edges []string) []string {
	if ns == "" {
		return edges
	}
	canonical := models.CanonicalNamespace(ns)
	for _, e := range edges {
		if e == canonical {
			return []string{e}
		}
	}
	return nil
}

// EdgeReach reports how many of the Apps reach a registered edge, and the
// namespaces they reach (projects.MemberApps).
func (s *Service) EdgeReach(_ context.Context, appIDs []uint) (int, []string, error) {
	namespaces := []string{}
	ids := uniqueUintIDs(appIDs)
	if len(ids) == 0 {
		return 0, namespaces, nil
	}
	edges, err := s.edgeNamespaces()
	if err != nil || len(edges) == 0 {
		return 0, namespaces, err
	}
	var apps []models.App
	if err := s.DB.Select("id", "namespace").Where("id IN ?", ids).Find(&apps).Error; err != nil {
		return 0, nil, err
	}
	reached := map[string]bool{}
	n := 0
	for _, a := range apps {
		r := appReach(a.Namespace, edges)
		if len(r) > 0 {
			n++
		}
		for _, ns := range r {
			reached[ns] = true
		}
	}
	for ns := range reached {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	return n, namespaces, nil
}

// PendingProjectApps lists the project's Apps (member and pinned, deleted
// ones included) that changed since the reference point of an edge
// namespace they reach: the namespace's last push, or an in-sync edge's
// ack, as pending changes measures it (projects.MemberApps).
func (s *Service) PendingProjectApps(_ context.Context, projectID uint) ([]projects.PendingApp, error) {
	out := []projects.PendingApp{}
	byProject, err := s.pendingAppsByProject([]uint{projectID})
	if err != nil {
		return nil, err
	}
	for _, p := range byProject[projectID] {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].AppID < out[j].AppID
	})
	return out, nil
}

// PendingProjectCounts counts, for each of the projects (nil: every
// project), its Apps that PendingProjectApps lists, in one query per edge
// namespace however many projects there are. A project with none is left
// out (projects.MemberApps).
func (s *Service) PendingProjectCounts(_ context.Context, projectIDs []uint) (map[uint]int, error) {
	out := map[uint]int{}
	if projectIDs != nil && len(projectIDs) == 0 {
		return out, nil
	}
	byProject, err := s.pendingAppsByProject(projectIDs)
	if err != nil {
		return nil, err
	}
	for id, apps := range byProject {
		if len(apps) > 0 {
			out[id] = len(apps)
		}
	}
	return out, nil
}

// pendingAppsByProject is PendingProjectApps for the projects (nil: every
// project), by project and then App.
func (s *Service) pendingAppsByProject(projectIDs []uint) (map[uint]map[uint]*projects.PendingApp, error) {
	out := map[uint]map[uint]*projects.PendingApp{}
	edges, err := s.edgeNamespaces()
	if err != nil || len(edges) == 0 {
		return out, err
	}
	sync := s.SyncStatusService
	if sync == nil {
		sync = NewSyncStatusService(s.DB)
	}
	for _, ns := range edges {
		since, _, err := sync.pendingSince(ns)
		if err != nil {
			return nil, err
		}
		q := s.DB.Unscoped().Model(&models.App{}).
			Select("id", "project_id", "name", "managed_by_project", "created_at", "updated_at", "deleted_at").
			Where("(namespace = '' OR namespace IN ?)", models.NamespaceAliases(ns))
		if projectIDs == nil {
			q = q.Where("project_id IS NOT NULL")
		} else {
			q = q.Where("project_id IN ?", projectIDs)
		}
		if since == nil {
			q = q.Where("deleted_at IS NULL")
		} else {
			q = q.Where("(updated_at > ? OR deleted_at > ?)", *since, *since)
		}
		var rows []struct {
			ID               uint
			ProjectID        uint
			Name             string
			ManagedByProject bool
			CreatedAt        time.Time
			UpdatedAt        time.Time
			DeletedAt        gorm.DeletedAt
		}
		if err := q.Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			row := pendingChangeRow{CreatedAt: changeTime{Time: r.CreatedAt, Valid: true}, UpdatedAt: changeTime{Time: r.UpdatedAt, Valid: true}}
			if r.DeletedAt.Valid {
				row.DeletedAt = changeTime{Time: r.DeletedAt.Time, Valid: true}
			}
			change, ok := classifyPendingChange(row, since)
			if !ok {
				continue
			}
			byApp := out[r.ProjectID]
			if byApp == nil {
				byApp = map[uint]*projects.PendingApp{}
				out[r.ProjectID] = byApp
			}
			p := byApp[r.ID]
			if p == nil {
				p = &projects.PendingApp{AppID: r.ID, Name: r.Name, Member: r.ManagedByProject}
				byApp[r.ID] = p
			}
			if p.At.IsZero() || change.at.After(p.At) {
				p.Change, p.At = change.kind, change.at
			}
			p.Namespaces = append(p.Namespaces, ns)
		}
	}
	return out, nil
}
