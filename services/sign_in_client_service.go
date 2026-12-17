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

// Policies lists the policy pack assignments of agentType (every agent
// type when empty): the Studio-wide one first, then per project.
func (s *SignInClientService) Policies(agentType string) ([]models.AgentPolicyAssignment, error) {
	q := s.db.Order("agent_type, project_id IS NOT NULL, project_id")
	if agentType != "" {
		q = q.Where("agent_type = ?", agentType)
	}
	var out []models.AgentPolicyAssignment
	return out, q.Find(&out).Error
}

// AssignPolicy sets the policy pack of agentType, Studio-wide (projectID
// nil) or for one project. The reference is opaque until the pack catalog
// validates it (midsommar-clean-z1yp); the checksum stays empty.
func (s *SignInClientService) AssignPolicy(agentType string, projectID *uint, packID, packVersion string) (*models.AgentPolicyAssignment, error) {
	if _, err := s.Get(agentType); err != nil {
		return nil, err
	}
	packID, packVersion = strings.TrimSpace(packID), strings.TrimSpace(packVersion)
	if packID == "" || len(packID) > 255 {
		return nil, signInInvalid("pack_id must be 1 to 255 characters")
	}
	if packVersion == "" || len(packVersion) > 64 {
		return nil, signInInvalid("pack_version must be 1 to 64 characters")
	}
	if projectID != nil {
		if err := s.requireProject(*projectID); err != nil {
			return nil, err
		}
	}
	var out *models.AgentPolicyAssignment
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var a models.AgentPolicyAssignment
		q := tx.Where("agent_type = ?", agentType)
		if projectID == nil {
			q = q.Where("project_id IS NULL")
		} else {
			q = q.Where("project_id = ?", *projectID)
		}
		err := q.First(&a).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			a = models.AgentPolicyAssignment{AgentType: agentType, ProjectID: projectID}
		case err != nil:
			return err
		}
		a.PackID, a.PackVersion, a.Checksum = packID, packVersion, ""
		if err := tx.Save(&a).Error; err != nil {
			return err
		}
		out = &a
		return nil
	})
	return out, err
}

// RemovePolicy removes the assignment of agentType for projectID (nil: the
// Studio-wide one). It reports whether there was one.
func (s *SignInClientService) RemovePolicy(agentType string, projectID *uint) (bool, error) {
	q := s.db.Where("agent_type = ?", agentType)
	if projectID == nil {
		q = q.Where("project_id IS NULL")
	} else {
		q = q.Where("project_id = ?", *projectID)
	}
	res := q.Delete(&models.AgentPolicyAssignment{})
	return res.RowsAffected > 0, res.Error
}
