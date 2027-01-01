package services

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/secrets"
)

// The ID of a user in a sign-in is the same each time, and apart from other users'.
func TestSignInUser(t *testing.T) {
	assert.Equal(t, signInUser(1), signInUser(1))
	assert.NotEqual(t, signInUser(1), signInUser(2))
	assert.NotEqual(t, signInUser(1), secrets.LookupHash("1"), "not that of another value")
}
