package grpc

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The hub's refusals of the edge's token are reported as such, on the
// stream and at registration; other errors are not.
func TestCredentialsRefused(t *testing.T) {
	c := &SimpleEdgeClient{}
	denied := status.Error(codes.PermissionDenied, `token is for namespace "team-a", not "team-b"`)
	assert.Contains(t, credentialsRefused(denied), "bound to another namespace")
	assert.Equal(t, "CREDENTIALS_REFUSED", c.categorizeStreamError(denied))
	revoked := status.Error(codes.Unauthenticated, "edge token revoked")
	assert.Contains(t, credentialsRefused(revoked), "revoked")
	assert.Equal(t, "CREDENTIALS_REFUSED", c.categorizeStreamError(revoked))
	assert.Empty(t, credentialsRefused(status.Error(codes.Unavailable, "down")))
	assert.Empty(t, credentialsRefused(errors.New("EOF")))
}
