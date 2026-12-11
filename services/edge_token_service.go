package services

import (
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/edge_management"
)

// Edge tokens are the namespace-bound credentials edges present to the hub
// (E-H4, midsommar-clean-vhgj.11). Administrators create them (the token is
// returned once), list them and revoke them.

// maxEdgeTokenNameLength matches the edge_tokens.name column.
const maxEdgeTokenNameLength = 200

// ErrEdgeTokenInput is a request an administrator can fix (empty name, a
// namespace this edition does not serve).
var ErrEdgeTokenInput = errors.New("invalid edge token request")

// edgeTokenNamespace checks namespace with the edge management service and
// returns its canonical form. Community Edition serves the default namespace
// only: a token for any other would authenticate an edge the hub then
// serves as default, so it is refused rather than silently re-scoped.
func (s *Service) edgeTokenNamespace(namespace string) (string, error) {
	want := models.CanonicalNamespace(namespace)
	em := s.EdgeManagementService
	if em == nil { // a hand-built Service (tests)
		em = edge_management.NewService(s.DB)
	}
	if got := models.CanonicalNamespace(em.GetNamespaceForEdge(namespace)); got != want {
		return "", fmt.Errorf("%w: namespace %q: %v", ErrEdgeTokenInput, want, edge_management.ErrEnterpriseFeature)
	}
	return want, nil
}

// CreateEdgeToken creates a token for namespace and returns it with its row.
// The token is not stored and cannot be read again.
func (s *Service) CreateEdgeToken(namespace, name string, createdBy uint) (string, *models.EdgeToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil, fmt.Errorf("%w: name is required", ErrEdgeTokenInput)
	}
	if len(name) > maxEdgeTokenNameLength {
		return "", nil, fmt.Errorf("%w: name exceeds %d characters", ErrEdgeTokenInput, maxEdgeTokenNameLength)
	}
	ns, err := s.edgeTokenNamespace(namespace)
	if err != nil {
		return "", nil, err
	}
	return models.NewEdgeToken(s.DB, ns, name, createdBy)
}

// ListEdgeTokens lists the tokens of namespace, or of every namespace when
// it is empty. Community Edition lists the default namespace only.
func (s *Service) ListEdgeTokens(namespace string) ([]models.EdgeToken, error) {
	if namespace != "" || !edge_management.IsEnterpriseAvailable() {
		ns, err := s.edgeTokenNamespace(namespace)
		if err != nil {
			return nil, err
		}
		namespace = ns
	}
	return models.ListEdgeTokens(s.DB, namespace)
}

// RevokeEdgeToken revokes a token (models.ErrEdgeTokenNotFound when there is
// none with this ID).
func (s *Service) RevokeEdgeToken(id string) (*models.EdgeToken, error) {
	return models.RevokeEdgeToken(s.DB, id)
}
