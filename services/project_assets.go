package services

import (
	"context"
	"errors"
	"fmt"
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
