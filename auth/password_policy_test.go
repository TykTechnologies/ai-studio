package auth

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPasswordPolicySpecialCharacters(t *testing.T) {
	cases := []struct {
		name     string
		password string
		special  bool
	}{
		{"underscore", "qweASD123_", true},
		{"hyphen", "qweASD123-", true},
		{"tilde", "qweASD123~", true},
		{"space", "qweASD123 ", true},
		{"plus and equals", "qweASD123+=", true},
		{"non-ASCII symbol", "qweASD123€", true},
		{"non-ASCII letter", "qweASD123é", true},
		{"letters and digits only", "qweASD123", false},
		{"long letters and digits", "abcdefghijKLMNOP0123456789", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePassword(tc.password)
			if tc.special {
				assert.NoError(t, err)
				return
			}
			var pe *PasswordPolicyError
			require.True(t, errors.As(err, &pe), "want a PasswordPolicyError, got %v", err)
			assert.Equal(t, []PasswordRule{PasswordRuleSpecial}, pe.Failed)
			assert.Equal(t, passwordClassesMessage, err.Error())
		})
	}
}

func TestPasswordPolicyFailures(t *testing.T) {
	p := DefaultPasswordPolicy()
	cases := []struct {
		password string
		failed   []PasswordRule
	}{
		{"Password123!", nil},
		{"qwe123", []PasswordRule{PasswordRuleLength, PasswordRuleUpper, PasswordRuleSpecial}},
		{"password", []PasswordRule{PasswordRuleUpper, PasswordRuleDigit, PasswordRuleSpecial}},
		{"Password1", []PasswordRule{PasswordRuleSpecial}},
		{"PASSWORD1!", []PasswordRule{PasswordRuleLower}},
		{"", []PasswordRule{PasswordRuleLength, PasswordRuleUpper, PasswordRuleLower, PasswordRuleDigit, PasswordRuleSpecial}},
		// Length counts characters, not bytes: seven characters, ten bytes.
		{"Aa1!ééé", []PasswordRule{PasswordRuleLength}},
		{"Aa1!éééé", nil},
	}
	for _, tc := range cases {
		t.Run(tc.password, func(t *testing.T) {
			assert.Equal(t, tc.failed, p.Failures(tc.password))
		})
	}
}

func TestPasswordPolicyMessages(t *testing.T) {
	err := ValidatePassword("Aa1!")
	require.Error(t, err)
	assert.Equal(t, fmt.Sprintf("password must be at least %d characters long", DefaultPasswordPolicy().MinLength), err.Error())

	err = ValidatePassword("password123!")
	require.Error(t, err)
	assert.Equal(t, passwordClassesMessage, err.Error())
}

// Every password the pre-2.4 rule accepted is still accepted: the old
// special set is a subset of "anything outside [A-Za-z0-9]".
func TestPasswordPolicyAcceptsOldSpecialSet(t *testing.T) {
	const oldSpecial = `!@#$%^&*(),.?":{}|<>`
	minLength := DefaultPasswordPolicy().MinLength
	for _, r := range oldSpecial {
		for _, base := range []string{"Passw0rd", "aB3xxxxx", "Zz9"} {
			pw := base + string(r)
			if n := minLength - len(pw); n > 0 {
				pw += strings.Repeat("y", n)
			}
			assert.NoError(t, ValidatePassword(pw), "%q", pw)
			assert.NoError(t, ValidatePassword(string(r)+pw), "%q", string(r)+pw)
		}
	}
}

func TestDefaultPasswordPolicy(t *testing.T) {
	assert.Equal(t, PasswordPolicy{
		MinLength:      8,
		RequireUpper:   true,
		RequireLower:   true,
		RequireDigit:   true,
		RequireSpecial: true,
	}, DefaultPasswordPolicy())
}
