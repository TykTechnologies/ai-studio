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
// Workspace (fixed at create) and timestamps.
type toolSpec struct {
	Name                  string   `json:"name"`
	Description           string   `json:"description"`
	ToolType              string   `json:"tool_type"`
	OASSpec               string   `json:"oas_spec"`
	PrivacyScore          int      `json:"privacy_score"`
	AuthKey               string   `json:"auth_key"`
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
		PrivacyScore: t.PrivacyScore, AuthKey: t.AuthKey, AuthSchemaName: t.AuthSchemaName,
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
			if !created && s.SystemEvents != nil {
				s.SystemEvents.EmitToolUpdated(t, t.ID, 0)
			}
		},
	}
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
	// graph. The graph's edges between live tools, in one query, walked in
	// memory.
	var edges []struct{ ToolID, DependencyID uint }
	if err := s.DB.Table("tool_dependencies").Select("tool_dependencies.tool_id, tool_dependencies.dependency_id").
		Joins("JOIN tools t ON t.id = tool_dependencies.tool_id AND t.deleted_at IS NULL").
		Joins("JOIN tools d ON d.id = tool_dependencies.dependency_id AND d.deleted_at IS NULL").
		Scan(&edges).Error; err != nil {
		return err
	}
	next := map[uint][]uint{}
	for _, e := range edges {
		next[e.ToolID] = append(next[e.ToolID], e.DependencyID)
	}
	for i := range deps {
		if reaches(next, deps[i].ID, tool.ID) {
			return fmt.Errorf("%w: tool %q already depends on this tool", ErrToolDependency, deps[i].Name)
		}
	}
	return nil
}

// reaches reports whether target can be reached from start along next.
func reaches(next map[uint][]uint, start, target uint) bool {
	seen := map[uint]bool{start: true}
	queue := []uint{start}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == target {
			return true
		}
		for _, n := range next[id] {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
	}
	return false
}

// setToolRelations replaces a tool's filters and dependencies.
func (s *Service) setToolRelations(id uint, filterIDs, depIDs []uint) error {
	if err := s.SetToolFilters(id, filterIDs); err != nil {
		return err
	}
	return s.SetToolDependencies(id, depIDs)
}
