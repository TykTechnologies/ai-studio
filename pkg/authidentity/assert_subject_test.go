package authidentity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeSubjectPattern(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "",
		"*@acme.com":                   "*@acme.com",
		" *@Acme.com , bob ,00u1abcd ": "*@Acme.com,bob,00u1abcd",
	} {
		got, err := NormalizeSubjectPattern(in)
		assert.NoError(t, err, in)
		assert.Equal(t, want, got)
	}
	// Never read as "any value", nor as something else than was meant.
	for _, in := range []string{" ", ",", "*@acme.com,", "*", "*@", "*@*", "*@*.acme.com", "*@a@b", "bob*", "a*@acme.com", "bob\n", "\xff", strings.Repeat("x", 1025)} {
		_, err := NormalizeSubjectPattern(in)
		assert.Error(t, err, "%q", in)
	}
}

func TestSubjectPatternPermits(t *testing.T) {
	for _, tc := range []struct {
		pattern, subject string
		want             bool
	}{
		{"", "anyone", true},
		{"", "", false},
		{"*@acme.com", "bob@acme.com", true},
		{"*@acme.com", "BOB@ACME.Com", true},
		{"*@ACME.com", "bob@acme.com", true},
		{"*@acme.com,*@acme.de", "bob@acme.de", true},
		{"*@acme.com", "bob@acme.com.evil.example", false},
		{"*@acme.com", "bob@evil-acme.com", false},
		{"*@acme.com", "bob@mail.acme.com", false},
		{"*@acme.com", "bob@evil.example@acme.com", false},
		{"*@acme.com", "bob@acme.com@evil.example", false},
		{"*@acme.com", "@acme.com", false},
		{"*@acme.com", "acme.com", false},
		{"*@acme.com", "bob@acme.com ", false},
		{"*@kiosk.com", "bob@Kiosk.com", false}, // the Kelvin sign folds to k in Unicode
		{"*@sale.com", "bob@ſale.com", false},   // the long s folds to s
		{"bob", "Bob", true},
		{"bob", "bobby", false},
		{"bob", "", false},
	} {
		assert.Equal(t, tc.want, SubjectPatternPermits(tc.pattern, tc.subject), "%q %q", tc.pattern, tc.subject)
	}
}
