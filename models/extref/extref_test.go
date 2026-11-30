package extref

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateExternalID(t *testing.T) {
	valid := []string{
		"", // not set
		"a",
		"0",
		"my-llm",
		"prod/team-a/openai.gpt-4o",
		"ns_1/name.v2",
		"a-b",
		strings.Repeat("a", MaxExternalIDLength),
	}
	for _, id := range valid {
		if err := ValidateExternalID(id); err != nil {
			t.Errorf("ValidateExternalID(%q) = %v, want nil", id, err)
		}
	}
	invalid := []string{
		"A",
		"My-LLM",
		"-a",
		"a-",
		"/a",
		"a/",
		".a",
		"a.",
		"_a",
		"a_",
		"a b",
		"a\nb",
		"ä",
		"a:b",
		"a?b",
		"a%2Fb",
		" a",
		strings.Repeat("a", MaxExternalIDLength+1),
	}
	for _, id := range invalid {
		err := ValidateExternalID(id)
		if !errors.Is(err, ErrInvalidExternalID) {
			t.Errorf("ValidateExternalID(%q) = %v, want ErrInvalidExternalID", id, err)
		}
	}
}

func TestValidateManagedBy(t *testing.T) {
	if err := ValidateManagedBy(""); err != nil {
		t.Errorf("empty: %v", err)
	}
	if err := ValidateManagedBy("Tyk Operator"); err != nil {
		t.Errorf("free-form: %v", err)
	}
	if err := ValidateManagedBy(strings.Repeat("x", MaxManagedByLength)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if err := ValidateManagedBy(strings.Repeat("x", MaxManagedByLength+1)); !errors.Is(err, ErrInvalidManagedBy) {
		t.Errorf("over the limit: %v, want ErrInvalidManagedBy", err)
	}
}

func TestCheckChange(t *testing.T) {
	cases := []struct {
		stored, desired string
		want            error
	}{
		{"", "", nil},
		{"", "adopt-me", nil}, // adoption: set once while empty
		{"a", "a", nil},
		{"a", "b", ErrExternalIDImmutable},
		{"a", "", ErrExternalIDImmutable},
		{"", "Bad", ErrInvalidExternalID},
	}
	for _, c := range cases {
		err := CheckChange(c.stored, c.desired)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("CheckChange(%q, %q) = %v, want %v", c.stored, c.desired, err, c.want)
		}
	}
}
