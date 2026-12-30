package services

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// AgentTypeService manages the agent type catalog: the built-in types, those
// an admin added, and those discovered in traffic.
type AgentTypeService struct {
	db     *gorm.DB
	events *SystemEventEmitter // nil: no events
}

// NewAgentTypeService creates an AgentTypeService.
func NewAgentTypeService(db *gorm.DB, events *SystemEventEmitter) *AgentTypeService {
	return &AgentTypeService{db: db, events: events}
}

var (
	ErrAgentTypeNotFound = errors.New("agent type not found")
	ErrAgentTypeExists   = errors.New("an agent type with this id already exists")
	ErrAgentTypeBuiltin  = errors.New("a built-in agent type cannot be deleted")
	ErrAgentTypeAssigned = errors.New("a policy pack is assigned to the agent type; remove the assignment first")
	ErrAgentTypeLimit    = fmt.Errorf("there can be at most %d custom agent types", models.MaxCustomAgentTypes)
)

// AgentTypeInputError is a refused field.
type AgentTypeInputError struct{ Msg string }

func (e *AgentTypeInputError) Error() string { return e.Msg }

func agentTypeInvalid(format string, args ...any) error {
	return &AgentTypeInputError{Msg: fmt.Sprintf(format, args...)}
}

// AgentTypeInput is what an admin sets on an agent type. Name and
// UserAgentPattern are nil to keep them. A built-in type's name is fixed, and
// so is the detection of one the gateway recognises in code.
type AgentTypeInput struct {
	Name             *string
	UserAgentPattern *string // "" for none
	MinVersion       *string // "" for any
	BlockedVersions  *[]string
}

// AgentTypeList is the catalog, with how full the discovered part is.
type AgentTypeList struct {
	Types           []models.CatalogAgentType
	Discovered      int
	DiscoveredLimit int
}

// Fixed once created: records and assignments refer to it.
var agentTypeIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9_]{0,62}[a-z0-9])?$`)

const (
	maxBlockedVersions   = 100
	maxAgentTypeNameSize = 255
)

// List returns the catalog by name: built-in types first, then custom, then
// discovered ones.
func (s *AgentTypeService) List() (*AgentTypeList, error) {
	out := &AgentTypeList{Types: []models.CatalogAgentType{}, DiscoveredLimit: models.MaxDiscoveredAgentTypes}
	err := s.db.Order("CASE status WHEN 'builtin' THEN 0 WHEN 'custom' THEN 1 ELSE 2 END, name, id").Find(&out.Types).Error
	for _, t := range out.Types {
		if t.Status == models.AgentTypeStatusDiscovered {
			out.Discovered++
		}
	}
	return out, err
}

// Get returns one agent type.
func (s *AgentTypeService) Get(id string) (*models.CatalogAgentType, error) {
	return getAgentType(s.db, id)
}

func getAgentType(db *gorm.DB, id string) (*models.CatalogAgentType, error) {
	var t models.CatalogAgentType
	err := db.Where("id = ?", id).Take(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrAgentTypeNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// Create adds a custom agent type. The id of a discovered one makes that a
// custom type and keeps when it was seen.
func (s *AgentTypeService) Create(id string, in AgentTypeInput, userID uint) (*models.CatalogAgentType, error) {
	if !agentTypeIDPattern.MatchString(id) {
		return nil, agentTypeInvalid("id must be 1 to 64 lowercase letters, digits or '_', starting and ending with a letter or digit")
	}
	if in.Name == nil {
		return nil, agentTypeInvalid("name is required")
	}
	return s.write(id, in, userID, true)
}

// Update changes an agent type. A built-in type has only version rules to
// change, and a pattern unless the gateway recognises it itself. Setting
// anything on a discovered type makes it a custom one.
func (s *AgentTypeService) Update(id string, in AgentTypeInput, userID uint) (*models.CatalogAgentType, error) {
	if in == (AgentTypeInput{}) {
		return nil, agentTypeInvalid("nothing to change: set name, detection, min_version or blocked_versions")
	}
	return s.write(id, in, userID, false)
}

func (s *AgentTypeService) write(id string, in AgentTypeInput, userID uint, create bool) (*models.CatalogAgentType, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	var out *models.CatalogAgentType
	edges := false // what edges detect changed
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := lockAgentTypes(tx); err != nil {
			return err
		}
		t, err := getAgentTypeForUpdate(tx, id)
		switch {
		case errors.Is(err, ErrAgentTypeNotFound) && create:
			t = &models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent}
		case err != nil:
			return err
		case create && t.Status != models.AgentTypeStatusDiscovered:
			return ErrAgentTypeExists
		}
		if t.Status == models.AgentTypeStatusBuiltin {
			if in.Name != nil && *in.Name != t.Name {
				return agentTypeInvalid("a built-in agent type has a fixed name")
			}
			if p := in.UserAgentPattern; p != nil && *p != "" && *p != t.Detection.UserAgentPattern && agentident.Detects(t.ID) {
				return agentTypeInvalid("the gateway recognises this agent type itself; detection.user_agent_pattern cannot be set")
			}
			in.Name = nil
		} else if t.Status != models.AgentTypeStatusCustom {
			var n int64
			if err := tx.Model(&models.CatalogAgentType{}).Where("status = ?", models.AgentTypeStatusCustom).Count(&n).Error; err != nil {
				return err
			}
			if n >= models.MaxCustomAgentTypes {
				return ErrAgentTypeLimit
			}
			t.Status = models.AgentTypeStatusCustom
		}
		if in.Name != nil {
			t.Name = *in.Name
		}
		if p := in.UserAgentPattern; p != nil && *p != t.Detection.UserAgentPattern {
			// One that is stored may match an agent that is built in now.
			if *p != "" {
				if _, err := agentident.ParsePattern(*p); err != nil {
					return agentTypeInvalid("user_agent_pattern %v", err)
				}
			}
			if err := agentTypePatternFree(tx, t, *p); err != nil {
				return err
			}
			t.Detection.UserAgentPattern, edges = *p, true
		}
		if in.MinVersion != nil {
			t.MinVersion = *in.MinVersion
		}
		if in.BlockedVersions != nil {
			t.BlockedVersions = *in.BlockedVersions
		}
		out = t
		// Only what an admin sets: traffic updates the rest.
		if t.CreatedAt.IsZero() {
			return tx.Create(t).Error
		}
		return tx.Model(t).Select("name", "status", "min_version", "blocked_versions", "detection").Updates(t).Error
	})
	if models.IsUniqueViolation(err) { // discovered just now
		return nil, ErrAgentTypeExists
	}
	if err != nil {
		return nil, err
	}
	if edges {
		s.emit(id, userID)
	}
	return out, nil
}

// normalize checks the fields and brings them into their stored form. write
// checks a pattern, if it is not the stored one.
func (in *AgentTypeInput) normalize() error {
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len(name) > maxAgentTypeNameSize {
			return agentTypeInvalid("name must be 1 to %d characters", maxAgentTypeNameSize)
		}
		in.Name = &name
	}
	if in.UserAgentPattern != nil {
		p := strings.ToLower(strings.TrimSpace(*in.UserAgentPattern))
		in.UserAgentPattern = &p
	}
	if in.MinVersion != nil {
		v := strings.TrimSpace(*in.MinVersion)
		if v != "" && !agentident.ValidVersion(v) {
			return agentTypeInvalid("min_version must be a version such as 2.1.0")
		}
		in.MinVersion = &v
	}
	if in.BlockedVersions != nil {
		if len(*in.BlockedVersions) > maxBlockedVersions {
			return agentTypeInvalid("blocked_versions must have at most %d versions", maxBlockedVersions)
		}
		blocked, seen := []string{}, map[string]bool{}
		for _, v := range *in.BlockedVersions {
			v = strings.TrimSpace(v)
			if !agentident.ValidVersion(v) {
				return agentTypeInvalid("blocked_versions: %.80q is not a version such as 2.1.0", v)
			}
			if !seen[v] {
				seen[v] = true
				blocked = append(blocked, v)
			}
		}
		in.BlockedVersions = &blocked
	}
	return nil
}

// agentTypePatternFree refuses a pattern another type has, and one more than a
// Microgateway uses: built-in types can have a pattern besides the custom ones.
// A type that has one can always change it. Patterns may overlap: the more
// specific one wins.
func agentTypePatternFree(tx *gorm.DB, t *models.CatalogAgentType, pattern string) error {
	if pattern == "" {
		return nil
	}
	var others []models.CatalogAgentType
	if err := tx.Where("status <> ? AND id <> ?", models.AgentTypeStatusDiscovered, t.ID).Find(&others).Error; err != nil {
		return err
	}
	patterns := 0
	for _, o := range others {
		if o.Detection.UserAgentPattern == pattern {
			return agentTypeInvalid("user_agent_pattern %q is already used by agent type %q", pattern, o.ID)
		}
		if o.Detection.UserAgentPattern != "" {
			patterns++
		}
	}
	if t.Detection.UserAgentPattern == "" && patterns >= agentident.MaxCustomAgents {
		return agentTypeInvalid("%d agent types have a user_agent_pattern already, and a Microgateway uses no more than %d. Clear the pattern of an agent type you no longer need, or delete that type, then try again", patterns, agentident.MaxCustomAgents)
	}
	return nil
}

// Delete removes a custom or discovered agent type. A client that is still
// used comes back as a discovered one, without the session caps of this one.
func (s *AgentTypeService) Delete(id string, userID uint) error {
	edges := false
	err := s.db.Transaction(func(tx *gorm.DB) error {
		t, err := getAgentTypeForUpdate(tx, id)
		if err != nil {
			return err
		}
		if t.Status == models.AgentTypeStatusBuiltin {
			return ErrAgentTypeBuiltin
		}
		assigned, err := policyAssigned(tx, "agent_type = ?", id)
		if err != nil {
			return err
		}
		if assigned {
			return ErrAgentTypeAssigned
		}
		edges = t.Status == models.AgentTypeStatusCustom && t.Detection.UserAgentPattern != ""
		if err := models.DeleteSessionCaps(tx, models.SessionCapAgentType, id); err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&models.CatalogAgentType{}).Error
	})
	if err == nil && edges {
		s.emit(id, userID)
	}
	return err
}

func (s *AgentTypeService) emit(id string, userID uint) {
	if s.events != nil {
		s.events.EmitAgentTypesChanged(id, userID)
	}
}

// lockAgentTypes lets one admin write at a time, for the limit and the
// patterns, on PostgreSQL (SQLite serializes writers already).
func lockAgentTypes(tx *gorm.DB) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "agent-types").Error
}

func getAgentTypeForUpdate(tx *gorm.DB, id string) (*models.CatalogAgentType, error) {
	if tx.Dialector.Name() == "postgres" {
		tx = tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return getAgentType(tx, id)
}
