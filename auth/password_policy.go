package auth

import "fmt"

// PasswordPolicy is the one set of password rules. The server enforces it
// (Register, password reset, admin user create) and serves it to the console
// in /auth/config, so the sign-up, reset, quick-start and Users forms check
// exactly what the server checks. No regex goes on the wire: the console
// implements the same four class checks from these fields.
type PasswordPolicy struct {
	// MinLength counts characters (Unicode code points), not bytes.
	MinLength      int  `json:"min_length"`
	RequireUpper   bool `json:"require_upper"`   // an ASCII letter A-Z
	RequireLower   bool `json:"require_lower"`   // an ASCII letter a-z
	RequireDigit   bool `json:"require_digit"`   // an ASCII digit 0-9
	RequireSpecial bool `json:"require_special"` // any character outside [A-Za-z0-9]
}

// PasswordRule names one rule of the policy a password failed.
type PasswordRule string

const (
	PasswordRuleLength  PasswordRule = "length"
	PasswordRuleUpper   PasswordRule = "upper"
	PasswordRuleLower   PasswordRule = "lower"
	PasswordRuleDigit   PasswordRule = "digit"
	PasswordRuleSpecial PasswordRule = "special"
)

// passwordClassesMessage is the message ValidatePasswordComplexity has
// always returned for a missing character class; API clients match on it.
const passwordClassesMessage = "password must contain at least one uppercase letter, one lowercase letter, one number, and one special character"

// DefaultPasswordPolicy returns the policy every password is checked
// against: at least 8 characters with an uppercase letter, a lowercase
// letter, a digit and a special character. Special is any character that is
// not an ASCII letter or digit (space, _, -, ~ and non-ASCII characters
// included), a superset of the fixed punctuation set used before 2.4, so the
// character rules accept every password they accepted before. The length is
// now counted in characters, not bytes: a password under 8 characters made
// partly of multibyte characters, which the old byte count let through, is
// refused. The rules run only when a password is set; existing passwords
// keep working.
func DefaultPasswordPolicy() PasswordPolicy {
	return PasswordPolicy{
		MinLength:      8,
		RequireUpper:   true,
		RequireLower:   true,
		RequireDigit:   true,
		RequireSpecial: true,
	}
}

// PasswordPolicyError is returned when a password breaks the policy. Failed
// lists every rule it broke, in policy order; Error() is the message
// ValidatePasswordComplexity has always returned.
type PasswordPolicyError struct {
	Failed  []PasswordRule
	message string
}

func (e *PasswordPolicyError) Error() string { return e.message }

// Failures returns the rules password breaks, in the order length, upper,
// lower, digit, special. It is empty when the password meets the policy.
func (p PasswordPolicy) Failures(password string) []PasswordRule {
	var hasUpper, hasLower, hasDigit, hasSpecial bool
	length := 0 // characters (code points), counted in the same pass
	for _, r := range password {
		length++
		switch {
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= '0' && r <= '9':
			hasDigit = true
		default:
			hasSpecial = true
		}
	}

	var failed []PasswordRule
	if length < p.MinLength {
		failed = append(failed, PasswordRuleLength)
	}
	if p.RequireUpper && !hasUpper {
		failed = append(failed, PasswordRuleUpper)
	}
	if p.RequireLower && !hasLower {
		failed = append(failed, PasswordRuleLower)
	}
	if p.RequireDigit && !hasDigit {
		failed = append(failed, PasswordRuleDigit)
	}
	if p.RequireSpecial && !hasSpecial {
		failed = append(failed, PasswordRuleSpecial)
	}
	return failed
}

// Validate returns nil when password meets the policy, otherwise a
// *PasswordPolicyError. The message names the length rule when the password
// is too short, and the character classes otherwise.
func (p PasswordPolicy) Validate(password string) error {
	failed := p.Failures(password)
	if len(failed) == 0 {
		return nil
	}
	msg := passwordClassesMessage
	if failed[0] == PasswordRuleLength {
		msg = fmt.Sprintf("password must be at least %d characters long", p.MinLength)
	}
	return &PasswordPolicyError{Failed: failed, message: msg}
}

// ValidatePassword checks password against DefaultPasswordPolicy.
func ValidatePassword(password string) error {
	return DefaultPasswordPolicy().Validate(password)
}
