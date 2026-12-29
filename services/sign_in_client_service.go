package services

import (
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthredirect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// SignInClientService manages the sign-in clients of coding agents and the
// policy packs assigned to their agent types (znqr.32). Admin only.
type SignInClientService struct {
	db *gorm.DB
}

// NewSignInClientService creates a SignInClientService.
func NewSignInClientService(db *gorm.DB) *SignInClientService {
	return &SignInClientService{db: db}
}

// Token lifetime bounds of a sign-in client: Claude Code refreshes about a
// minute before expiry and keeps retrying a revoked token until it expires
// (spike znqr.3), so neither very short nor very long lifetimes are useful.
const (
	MinSignInTokenTTLSeconds = 300
	MaxSignInTokenTTLSeconds = 86400
)

// ErrSignInClientNotFound: no sign-in client for the agent type.
var ErrSignInClientNotFound = errors.New("sign-in client not found")

// SignInValidationError is a refused field.
type SignInValidationError struct{ Msg string }

func (e *SignInValidationError) Error() string { return e.Msg }

func signInInvalid(format string, args ...any) error {
	return &SignInValidationError{Msg: fmt.Sprintf(format, args...)}
}

// List returns the sign-in clients, in SignInAgentTypes order.
func (s *SignInClientService) List() ([]models.OAuthClient, error) {
	var clients []models.OAuthClient
	if err := s.db.Where("agent_type <> ''").Find(&clients).Error; err != nil {
		return nil, err
	}
	byType := map[string]models.OAuthClient{}
	for _, c := range clients {
		byType[c.AgentType] = c
	}
	out := make([]models.OAuthClient, 0, len(clients))
	for _, t := range models.SignInAgentTypes {
		if c, ok := byType[t]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// Get returns the sign-in client of agentType.
func (s *SignInClientService) Get(agentType string) (*models.OAuthClient, error) {
	var c models.OAuthClient
	err := s.db.Where("agent_type = ? AND agent_type <> ''", agentType).First(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrSignInClientNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// SignInClientUpdate is what an admin may change on a sign-in client.
// Nil fields are left as they are; DefaultProjectID 0 clears the default.
type SignInClientUpdate struct {
	ClientName       *string
	RedirectURIs     []string
	TokenTTLSeconds  *int
	DefaultProjectID *uint
}

// Update changes a sign-in client. Its client_id, scope, grants and public
// auth method are fixed.
func (s *SignInClientService) Update(agentType string, u SignInClientUpdate) (*models.OAuthClient, error) {
	c, err := s.Get(agentType)
	if err != nil {
		return nil, err
	}
	set := map[string]any{}
	if u.ClientName != nil {
		name := strings.TrimSpace(*u.ClientName)
		if name == "" || len(name) > 255 {
			return nil, signInInvalid("client_name must be 1 to 255 characters")
		}
		set["client_name"] = name
	}
	if u.RedirectURIs != nil {
		if len(u.RedirectURIs) == 0 {
			return nil, signInInvalid("redirect_uris needs at least one loopback URI")
		}
		for _, uri := range u.RedirectURIs {
			// A sign-in client is public: only an http loopback redirect
			// (RFC 8252 section 7.3) keeps its code on the user's machine.
			if strings.Contains(uri, ",") || !oauthredirect.LoopbackMatch(uri, uri) {
				return nil, signInInvalid("redirect URI %q is not an http loopback URI (http://127.0.0.1/..., http://[::1]/... or http://localhost/...)", uri)
			}
		}
		set["redirect_uris"] = strings.Join(u.RedirectURIs, ",")
	}
	if u.TokenTTLSeconds != nil {
		ttl := *u.TokenTTLSeconds
		if ttl < MinSignInTokenTTLSeconds || ttl > MaxSignInTokenTTLSeconds {
			return nil, signInInvalid("token_ttl_seconds must be between %d and %d", MinSignInTokenTTLSeconds, MaxSignInTokenTTLSeconds)
		}
		set["token_ttl_seconds"] = ttl
	}
	if u.DefaultProjectID != nil {
		if *u.DefaultProjectID == 0 {
			set["default_project_id"] = nil
		} else {
			if err := s.requireProject(*u.DefaultProjectID); err != nil {
				return nil, err
			}
			set["default_project_id"] = *u.DefaultProjectID
		}
	}
	if len(set) > 0 {
		if err := s.db.Model(&models.OAuthClient{}).Where("id = ?", c.ID).Updates(set).Error; err != nil {
			return nil, err
		}
	}
	return s.Get(agentType)
}

func (s *SignInClientService) requireProject(id uint) error {
	var n int64
	if err := s.db.Model(&models.Project{}).Where("id = ?", id).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return signInInvalid("project %d does not exist", id)
	}
	return nil
}

// Policies lists the policy pack assignments that concern agentType (every
// agent type when empty): its own, and those of a project for every agent
// type (AgentType ""). Those of teams have a GroupID.
func (s *SignInClientService) Policies(agentType string) ([]models.AgentPolicyAssignment, error) {
	q := s.db.Order("agent_type, project_id IS NOT NULL, project_id")
	if agentType != "" {
		q = q.Where("agent_type IN (?, '')", agentType)
	}
	var out []models.AgentPolicyAssignment
	if err := q.Find(&out).Error; err != nil {
		return nil, err
	}
	q = s.db
	if agentType != "" {
		q = q.Where("agent_type = ?", agentType)
	}
	ofTeams, err := models.TeamPolicyAssignments(q)
	if err != nil {
		return nil, err
	}
	out = append(out, ofTeams...)
	return out, models.SetCurrentPolicyVersions(s.db, out)
}

// AssignPolicy assigns a policy pack to agentType, Studio-wide (projectID
// nil) or in one project. packVersion must be the pack's current version,
// which is what an assignment follows (PolicyPackService). confirmed is as for
// PolicyPackService.Publish.
func (s *SignInClientService) AssignPolicy(agentType string, projectID *uint, packID, packVersion string, confirmed ...string) (PolicyAssignmentChange, error) {
	if _, err := s.Get(agentType); err != nil {
		return PolicyAssignmentChange{}, err
	}
	change, err := NewPolicyPackService(s.db).Replace(agentType, projectID, packID, &packVersion, confirmed...)
	var invalid *PolicyPackInputError
	if errors.As(err, &invalid) {
		err = signInInvalid("%s", invalid.Msg)
	}
	return change, err
}

// RemovePolicy removes the assignment of agentType for projectID (nil: the
// Studio-wide one) and returns it, or nil if there was none.
func (s *SignInClientService) RemovePolicy(agentType string, projectID *uint) (*models.AgentPolicyAssignment, error) {
	var removed []models.AgentPolicyAssignment
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := policyTarget(lockRows(tx), agentType, projectID).Limit(1).Find(&removed).Error; err != nil || len(removed) == 0 {
			return err
		}
		return tx.Delete(&removed[0]).Error
	})
	if err != nil || len(removed) == 0 {
		return nil, err
	}
	return &removed[0], nil
}
