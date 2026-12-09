package services

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// C-L6: every login runs one password comparison, so the time it takes
// does not tell an unknown address, or a service account, from a wrong
// password.
func TestAuthenticateUser_ComparesAPasswordForEveryLogin(t *testing.T) {
	svc := NewService(setupUserTestDB(t))
	seedBcryptUser(t, svc)
	sa := models.NewUser()
	sa.Email, sa.AccountType, sa.EmailVerified = "svc@example.com", models.AccountTypeService, true
	require.NoError(t, sa.Create(svc.DB))

	var compared []string
	orig := models.IsPasswordValid
	t.Cleanup(func() { models.IsPasswordValid = orig })
	models.IsPasswordValid = func(password, hash string) bool {
		compared = append(compared, hash)
		return orig(password, hash)
	}

	for _, email := range []string{"legacy@example.com", "nobody@example.com", "svc@example.com"} {
		compared = nil
		_, err := svc.AuthenticateUser(email, "wrong horse")
		require.Error(t, err, email)
		require.Len(t, compared, 1, "%s: one comparison", email)
		assert.NotEmpty(t, compared[0], "%s: against a real hash", email)
	}
	assert.Equal(t, dummyPasswordHash(), compared[0], "the service account is compared against the dummy hash")
}
