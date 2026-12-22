package services

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/wsstamp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrToolDependency refuses an applied dependency list that names the tool
// itself or would close a dependency cycle.
var ErrToolDependency = errors.New("invalid tool dependency")

// toolSpec is a tool's operator-owned attributes: those of its create input
// (POST /tools) plus its filters and dependencies (by id, sorted: neither
// list is ordered). Server-owned fields are not in it: the slug (derived),
// file stores, Apps, auth plugins, ownership and submission fields, the
// Workspace (fixed at create) and timestamps. The auth key is compared by
// a digest, as the LLM view does, so the view never holds it.
type toolSpec struct {
	Name                  string   `json:"name"`
	Description           string   `json:"description"`
	ToolType              string   `json:"tool_type"`
	OASSpec               string   `json:"oas_spec"`
	PrivacyScore          int      `json:"privacy_score"`
	AuthKeyDigest         string   `json:"auth_key_digest"`
	AuthSchemaName        string   `json:"auth_schema_name"`
	Operations            []string `json:"operations"`
	Namespace             string   `json:"namespace"`
	Active                bool     `json:"active"`
	RESTAccessDisabled    bool     `json:"rest_access_disabled"`
	MCPAccessDisabled     bool     `json:"mcp_access_disabled"`
	TracingContentModeMax string   `json:"tracing_content_mode_max"`
	AllowInternalHost     bool     `json:"allow_internal_host"`
	FilterIDs             []uint   `json:"filters"`
	DependencyIDs         []uint   `json:"dependencies"`
}

func toolSpecOf(t *models.Tool) toolSpec {
	sp := toolSpec{
		Name: t.Name, Description: t.Description, ToolType: t.ToolType, OASSpec: t.OASSpec,
		PrivacyScore: t.PrivacyScore, AuthKeyDigest: digestOf(t.AuthKey), AuthSchemaName: t.AuthSchemaName,
		Operations: t.GetOperations(), Namespace: t.Namespace, Active: t.Active,
		RESTAccessDisabled: t.RESTAccessDisabled, MCPAccessDisabled: t.MCPAccessDisabled,
		TracingContentModeMax: t.TracingContentModeMax, AllowInternalHost: t.AllowInternalHost,
		FilterIDs: toolFilterIDs(t), DependencyIDs: toolDependencyIDs(t),
	}
	return sp
}

func toolFilterIDs(t *models.Tool) []uint {
	ids := []uint{}
	for _, f := range t.Filters {
		ids = append(ids, f.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func toolDependencyIDs(t *models.Tool) []uint {
	ids := []uint{}
	for _, d := range t.Dependencies {
		if d != nil {
			ids = append(ids, d.ID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// ToolApplyAdapter wires tools to Apply (PUT /tools/by-external-id/...).
// Create is the existing CreateToolWithOptions (hooks, the Default
// catalogue, the created event); Update saves the tool as PATCH /tools/{id}
// does and emits one updated event after it. Both then set the filters and
// dependencies (SetToolFilters, SetToolDependencies). Apply is a full
// replace: an empty filter or dependency list removes them all.
//
// desired is built by the API from the create input: Filters and
// Dependencies hold ids only, WorkspaceID the Workspace a create lands in.
func (s *Service) ToolApplyAdapter() ApplyAdapter[models.Tool] {
	return ApplyAdapter[models.Tool]{
		Kind: ExternalKindTool,
		Load: func(db *gorm.DB, id uint) (*models.Tool, error) {
			t := models.NewTool()
			if err := t.Get(db, id); err != nil {
				return nil, err
			}
			return t, nil
		},
		Owned: func(t *models.Tool) any { return toolSpecOf(t) },
		Create: func(db *gorm.DB, d *models.Tool) (*models.Tool, error) {
			active := d.Active
			rest, mcp := !d.RESTAccessDisabled, !d.MCPAccessDisabled
			tracing := d.TracingContentModeMax
			parent := db.Statement.Context
			if parent == nil {
				parent = context.Background()
			}
			ctx := wsstamp.WithWorkspace(parent, d.WorkspaceID)
			tool, err := s.CreateToolWithOptions(db.WithContext(ctx), d.Name, d.Description, d.ToolType, d.OASSpec,
				d.PrivacyScore, d.AuthSchemaName, d.AuthKey, ToolCreateOptions{
					Operations: d.GetOperations(), Namespace: d.Namespace, Active: &active,
					RESTAccessEnabled: &rest, MCPAccessEnabled: &mcp, TracingContentModeMax: &tracing,
					AllowInternalHost: d.AllowInternalHost, ExternalRef: d.ExternalRef,
				})
			if err != nil {
				return nil, err
			}
			if err := s.setToolRelations(tool.ID, toolFilterIDs(d), toolDependencyIDs(d)); err != nil {
				return nil, err
			}
			return s.GetToolByID(tool.ID)
		},
		Update: func(db *gorm.DB, stored, d *models.Tool) (*models.Tool, error) {
			// Everything that can refuse the apply comes before the first
			// write: a spec that changed, and the dependencies.
			if d.OASSpec != stored.OASSpec || d.ToolType != stored.ToolType {
				if err := ValidateToolOASSpec(d.ToolType, d.OASSpec); err != nil {
					return nil, err
				}
			}
			if err := s.checkToolDependencies(stored, toolDependencyIDs(d)); err != nil {
				return nil, err
			}
			stored.Name, stored.Description, stored.ToolType = d.Name, d.Description, d.ToolType
			stored.OASSpec, stored.PrivacyScore = d.OASSpec, d.PrivacyScore
			stored.AuthKey, stored.AuthSchemaName = d.AuthKey, d.AuthSchemaName
			stored.Namespace, stored.Active = d.Namespace, d.Active
			stored.RESTAccessDisabled, stored.MCPAccessDisabled = d.RESTAccessDisabled, d.MCPAccessDisabled
			stored.TracingContentModeMax, stored.AllowInternalHost = d.TracingContentModeMax, d.AllowInternalHost
			stored.AvailableOperations = d.AvailableOperations
			if d.ManagedBy != "" {
				stored.ManagedBy = d.ManagedBy
			}
			if err := stored.Update(s.DB); err != nil {
				return nil, err
			}
			if err := s.setToolRelations(stored.ID, toolFilterIDs(d), toolDependencyIDs(d)); err != nil {
				return nil, err
			}
			return s.GetToolByID(stored.ID)
		},
		AfterCommit: func(t *models.Tool, created bool) {
			// CreateToolWithOptions emitted the created event; an update
			// is announced once, with its filters and dependencies.
			if created {
				return
			}
			s.ToolUpdated(context.Background(), t.ID, 0)
			if s.SystemEvents != nil {
				s.SystemEvents.EmitToolUpdated(t, t.ID, 0)
			}
		},
	}
}

// ApplyTool is Apply for a tool. An apply that changes nothing brings the
// member Apps in line too (a query when they are): an earlier one may have
// stored the tool's access and then failed, or failed to reach the Apps, and
// repeating it is how its caller retries.
func (s *Service) ApplyTool(ctx context.Context, extID string, desired *models.Tool, opts ApplyOptions[models.Tool]) (ApplyResult[models.Tool], error) {
	res, err := Apply(ctx, s.DB, s.ToolApplyAdapter(), extID, desired, opts)
	if err == nil && !res.Changed {
		s.ToolUpdated(ctx, res.Object.ID, 0)
	}
	return res, err
}

// checkToolDependencies refuses dependencies that name the tool itself or
// depend on it already (a cycle), before anything is written.
func (s *Service) checkToolDependencies(tool *models.Tool, depIDs []uint) error {
	for _, id := range depIDs {
		if id == tool.ID {
			return fmt.Errorf("%w: a tool cannot depend on itself", ErrToolDependency)
		}
	}
	if len(depIDs) == 0 {
		return nil
	}
	// The dependencies in one query (names and ids only).
	var deps []models.Tool
	if err := s.DB.Select("id", "name").Where("id IN ?", depIDs).Find(&deps).Error; err != nil {
		return err
	}
	unique := map[uint]bool{}
	for _, id := range depIDs {
		unique[id] = true
	}
	if len(deps) != len(unique) {
		return fmt.Errorf("%w: a dependency does not exist", ErrToolDependency)
	}
	if tool.ID == 0 {
		return nil // nothing depends on a tool not yet created
	}
	// A cycle: a dependency that reaches this tool through the dependency
	// graph. Walked from the new dependencies one level at a time (one
	// query per level, live tools only), so only the part of the graph
	// they reach is read.
	seen := map[uint]bool{}
	frontier := make([]uint, 0, len(deps))
	for i := range deps {
		seen[deps[i].ID] = true
		frontier = append(frontier, deps[i].ID)
	}
	for len(frontier) > 0 && !seen[tool.ID] {
		var next []uint
		if err := s.DB.Table("tool_dependencies").
			Joins("JOIN tools d ON d.id = tool_dependencies.dependency_id AND d.deleted_at IS NULL").
			Where("tool_dependencies.tool_id IN ?", frontier).
			Pluck("tool_dependencies.dependency_id", &next).Error; err != nil {
			return err
		}
		frontier = frontier[:0]
		for _, id := range next {
			if !seen[id] {
				seen[id] = true
				frontier = append(frontier, id)
			}
		}
	}
	if seen[tool.ID] {
		return fmt.Errorf("%w: a dependency already depends on this tool", ErrToolDependency)
	}
	return nil
}

// setToolRelations replaces a tool's filters and dependencies.
func (s *Service) setToolRelations(id uint, filterIDs, depIDs []uint) error {
	if err := s.SetToolFilters(id, filterIDs); err != nil {
		return err
	}
	return s.SetToolDependencies(id, depIDs)
}
