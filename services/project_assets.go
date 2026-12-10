package services

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ValidateProjectAssets checks a project's asset set (normalised with
// projects.NormalizeAssets) with the rules an App in the project's
// Workspace is held to, since every member App receives the whole set:
//
//   - every asset exists (live);
//   - Model and Semantic Routers are active and in the project's Workspace
//     or the Default workspace (routers are hidden outside their Workspace;
//     the Default holds everything created before Workspaces);
//   - MCP servers are published, active and brokerable, and plugin resource
//     instances are of a known type whose access an App credential grants;
//   - the set passes the App privacy validation as a whole
//     (validatePrivacyScoresWithPluginResources, routers as providers, MCP
//     servers as ValidateMCPServerBindings compares them).
//
// Refusals wrap projects.ErrValidation and name the offending asset. It is
// the projects service's Deps.ValidateAssets.
func (s *Service) ValidateProjectAssets(ctx context.Context, workspaceID uint, assets []projects.Asset) error {
	if len(assets) == 0 {
		return nil
	}
	var llmIDs, toolIDs, dsIDs, mcpIDs, modelRouterIDs, semanticRouterIDs []uint
	type pluginKey struct {
		pluginID uint
		slug     string
	}
	pluginInstances := map[pluginKey][]string{}
	var pluginOrder []pluginKey
	for _, a := range assets {
		if a.Type == models.ProjectAssetPluginResource {
			pid, slug, inst, err := projects.ParsePluginAssetID(a.ID)
			if err != nil {
				return err
			}
			k := pluginKey{pid, slug}
			if _, ok := pluginInstances[k]; !ok {
				pluginOrder = append(pluginOrder, k)
			}
			pluginInstances[k] = append(pluginInstances[k], inst)
			continue
		}
		id, err := projects.AssetUintID(a)
		if err != nil {
			return err
		}
		switch a.Type {
		case models.ProjectAssetLLM:
			llmIDs = append(llmIDs, id)
		case models.ProjectAssetTool:
			toolIDs = append(toolIDs, id)
		case models.ProjectAssetDatasource:
			dsIDs = append(dsIDs, id)
		case models.ProjectAssetMCPServer:
			mcpIDs = append(mcpIDs, id)
		case models.ProjectAssetModelRouter:
			modelRouterIDs = append(modelRouterIDs, id)
		case models.ProjectAssetSemanticRouter:
			semanticRouterIDs = append(semanticRouterIDs, id)
		default:
			return fmt.Errorf("%w: unknown asset type %q", projects.ErrValidation, a.Type)
		}
	}

	db := s.DB.WithContext(ctx)
	for _, ref := range []struct {
		assetType string
		kind      ExternalKind
		ids       []uint
	}{
		{models.ProjectAssetLLM, ExternalKindLLM, llmIDs},
		{models.ProjectAssetTool, ExternalKindTool, toolIDs},
		{models.ProjectAssetDatasource, ExternalKindDatasource, dsIDs},
		{models.ProjectAssetMCPServer, "mcp_server", mcpIDs},
		{models.ProjectAssetModelRouter, "model_router", modelRouterIDs},
		{models.ProjectAssetSemanticRouter, "semantic_router", semanticRouterIDs},
	} {
		if err := RequireLiveIDs(db, ref.kind, ref.ids); err != nil {
			var unknown *ErrUnknownReferences
			if errors.As(err, &unknown) {
				return fmt.Errorf("%w: unknown %s %s", projects.ErrValidation, ref.assetType, strings.Join(unknown.Missing, ", "))
			}
			return err
		}
	}

	if err := s.requireProjectRouterWorkspace(db, workspaceID, &models.ModelRouter{}, "Model router", modelRouterIDs); err != nil {
		return err
	}
	if err := s.requireProjectRouterWorkspace(db, workspaceID, &models.SemanticRouter{}, "Semantic router", semanticRouterIDs); err != nil {
		return err
	}
	// Active (the administrator path: no team visibility applies to an
	// asset set, which the projects:write gate guards).
	if _, err := s.ValidateModelRouterBindings(0, true, modelRouterIDs); err != nil {
		return fmt.Errorf("%w: %w", projects.ErrValidation, err)
	}
	if _, err := s.ValidateSemanticRouterBindings(0, true, semanticRouterIDs); err != nil {
		return fmt.Errorf("%w: %w", projects.ErrValidation, err)
	}

	var pluginScores []int
	for _, k := range pluginOrder {
		prt, err := s.GetPluginResourceTypeByPluginAndSlug(k.pluginID, k.slug)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w: unknown plugin resource type %q of plugin %d", projects.ErrValidation, k.slug, k.pluginID)
			}
			return err
		}
		if err := s.rejectNonAppGranted(nil, prt, pluginInstances[k]); err != nil {
			if errors.Is(err, ErrResourceNotAppGranted) {
				return fmt.Errorf("%w: %w", projects.ErrValidation, err)
			}
			return err
		}
		if !prt.HasPrivacyScore {
			continue
		}
		scores, err := s.collectPluginResourcePrivacyScores(k.pluginID, k.slug, pluginInstances[k])
		if err != nil {
			return fmt.Errorf("collect privacy scores for %s: %w", k.slug, err)
		}
		pluginScores = append(pluginScores, scores...)
	}

	providers, err := s.modelRouterProviders(modelRouterIDs)
	if err != nil {
		return err
	}
	semantic, err := s.semanticRouterProviders(semanticRouterIDs)
	if err != nil {
		return err
	}
	providers = append(providers, semantic...)
	if err := s.validatePrivacyScoresWithPluginResources(dsIDs, llmIDs, toolIDs, pluginScores, providers...); err != nil {
		if errors.Is(err, ERRPrivacyScoreMismatch) {
			return fmt.Errorf("%w: %w", projects.ErrValidation, err)
		}
		return err
	}
	// MCP servers: published, active, brokerable, and within the privacy
	// of the set's LLMs (as on an App).
	if _, err := s.ValidateMCPServerBindings(0, true, llmIDs, mcpIDs); err != nil {
		if errors.Is(err, ErrMCPServerNotVisible) || errors.Is(err, ErrMCPServerNotBrokerable) || errors.Is(err, ERRPrivacyScoreMismatch) {
			return fmt.Errorf("%w: %w", projects.ErrValidation, err)
		}
		return err
	}
	return nil
}

// requireProjectRouterWorkspace refuses routers outside the project's
// Workspace and the Default workspace.
func (s *Service) requireProjectRouterWorkspace(db *gorm.DB, workspaceID uint, model interface{}, noun string, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	def, err := s.DefaultWorkspaceID()
	if err != nil {
		return err
	}
	project := models.EffectiveWorkspaceID(workspaceID, def)
	var rows []struct {
		ID          uint
		Name        string
		WorkspaceID uint
	}
	if err := db.Model(model).Select("id", "name", "workspace_id").Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		if w := models.EffectiveWorkspaceID(r.WorkspaceID, def); w != project && w != def {
			return fmt.Errorf("%w: %s %q is in another Workspace; use one in the project's Workspace or the Default workspace",
				projects.ErrValidation, noun, r.Name)
		}
	}
	return nil
}

// ProjectAssetNotEntitled returns the first of assets (normalised) that the
// user could not use in an App of their own in the portal, or nil when they
// could use them all: the limit on what a Project Lead may add to a project
// (DESIGN section 10), so a project never hands out an asset the Lead could
// not use. It applies the portal's App-builder rules: LLMs and Model and
// Semantic Routers through the user's teams' LLM catalogues, datasources
// through their data catalogues, tools (App-grantable) and MCP servers
// through their tool catalogues, plugin resource instances through their
// teams' plugin resource grants. The returned asset carries its name when
// it still exists.
func (s *Service) ProjectAssetNotEntitled(ctx context.Context, user *models.User, assets []projects.Asset) (*projects.Asset, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	if user == nil {
		a := assets[0]
		return &a, nil
	}
	db := s.DB.WithContext(ctx)
	ids := func(q *gorm.DB, col string) (map[string]bool, error) {
		var got []uint
		if err := q.Distinct(col).Pluck(col, &got).Error; err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(got))
		for _, id := range got {
			out[strconv.FormatUint(uint64(id), 10)] = true
		}
		return out, nil
	}
	entitled := map[string]func() (map[string]bool, error){
		models.ProjectAssetLLM: func() (map[string]bool, error) {
			llms, err := user.GetAccessibleLLMs(db)
			out := make(map[string]bool, len(llms))
			for _, l := range llms {
				out[strconv.FormatUint(uint64(l.ID), 10)] = true
			}
			return out, err
		},
		models.ProjectAssetDatasource: func() (map[string]bool, error) {
			list, err := user.GetAccessibleDataSources(db)
			out := make(map[string]bool, len(list))
			for _, d := range list {
				out[strconv.FormatUint(uint64(d.ID), 10)] = true
			}
			return out, err
		},
		models.ProjectAssetTool: func() (map[string]bool, error) {
			list, err := user.GetAccessibleTools(db, models.AppGrantableToolScope)
			out := make(map[string]bool, len(list))
			for _, t := range list {
				out[strconv.FormatUint(uint64(t.ID), 10)] = true
			}
			return out, err
		},
		models.ProjectAssetMCPServer: func() (map[string]bool, error) {
			return ids(models.AccessibleMCPServerQuery(db, user.ID), "mcp_servers.id")
		},
		models.ProjectAssetModelRouter: func() (map[string]bool, error) {
			return ids(models.AccessibleModelRouterQuery(db, user.ID), "model_routers.id")
		},
		models.ProjectAssetSemanticRouter: func() (map[string]bool, error) {
			return ids(models.AccessibleSemanticRouterQuery(db, user.ID), "semantic_routers.id")
		},
		models.ProjectAssetPluginResource: func() (map[string]bool, error) {
			grants, err := models.GetAllAccessiblePluginResources(db, user.ID)
			out := make(map[string]bool, len(grants))
			for _, g := range grants {
				if g.PluginResourceType == nil {
					continue
				}
				out[projects.PluginAssetID(g.PluginResourceType.PluginID, g.PluginResourceType.Slug, g.InstanceID)] = true
			}
			return out, err
		},
	}
	loaded := map[string]map[string]bool{}
	for _, a := range assets {
		set, ok := loaded[a.Type]
		if !ok {
			load, known := entitled[a.Type]
			if !known {
				denied := a
				return &denied, nil
			}
			var err error
			if set, err = load(); err != nil {
				return nil, fmt.Errorf("list %s entitlements of user %d: %w", a.Type, user.ID, err)
			}
			loaded[a.Type] = set
		}
		if !set[a.ID] {
			denied := a
			denied.Name = s.projectAssetName(db, a)
			return &denied, nil
		}
	}
	return nil, nil
}

// projectAssetName is the name of a numbered asset, "" when unknown.
func (s *Service) projectAssetName(db *gorm.DB, a projects.Asset) string {
	tables := map[string]string{
		models.ProjectAssetLLM:            "llms",
		models.ProjectAssetTool:           "tools",
		models.ProjectAssetDatasource:     "datasources",
		models.ProjectAssetMCPServer:      "mcp_servers",
		models.ProjectAssetModelRouter:    "model_routers",
		models.ProjectAssetSemanticRouter: "semantic_routers",
	}
	table, ok := tables[a.Type]
	if !ok {
		return ""
	}
	id, err := projects.AssetUintID(a)
	if err != nil {
		return ""
	}
	var names []string
	if err := db.Table(table).Where("id = ?", id).Limit(1).Pluck("name", &names).Error; err != nil || len(names) == 0 {
		return ""
	}
	return names[0]
}
