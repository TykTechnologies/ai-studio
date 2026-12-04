package tokenauth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type stubValidator struct{}

func (stubValidator) Update(Config) {}
func (stubValidator) Validate(context.Context, string, []uint) (*Result, error) {
	return nil, nil
}

func TestRegisterAndNew(t *testing.T) {
	prev := factory
	t.Cleanup(func() { Register(prev) })

	Register(nil)
	if Available() || New() != nil {
		t.Fatal("no validator registered: Available must be false and New nil")
	}
	Register(func() Validator { return stubValidator{} })
	if !Available() || New() == nil {
		t.Fatal("registered validator not returned")
	}
}

func TestSettingsWithDefaults(t *testing.T) {
	s := Settings{}.WithDefaults()
	if s.JWKSCacheTTL != time.Hour || s.JWKSMaxStale != 24*time.Hour || *s.Leeway != 30*time.Second {
		t.Errorf("defaults = %v %v %v", s.JWKSCacheTTL, s.JWKSMaxStale, *s.Leeway)
	}
	zero := time.Duration(0)
	if got := (Settings{Leeway: &zero}).WithDefaults(); *got.Leeway != 0 {
		t.Errorf("explicit zero leeway became %v", *got.Leeway)
	}
}

func TestBearerToken(t *testing.T) {
	for in, want := range map[string]string{
		"Bearer abc":    "abc",
		"bearer abc":    "abc",
		"  BEARER abc ": "abc",
		"abc":           "abc",
		"Bearer":        "",
		"":              "",
	} {
		if got := BearerToken(in); got != want {
			t.Errorf("BearerToken(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLooksLikeJWT(t *testing.T) {
	for in, want := range map[string]bool{
		"eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.sig":        true,
		"Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.sig": true,
		"eyJhbGciOiJub25lIn0.eyJzdWIiOiJ4In0.":            true,
		"sk-1234567890abcdef":                             false,
		"a.b.c":                                           false,
		"ewogImFsZyI6ICJSUzI1NiJ9.eyJzdWIiOiJ4In0.sig":    true, // header JSON starting with a newline
		"eyJub3Rqc29u.eyJzdWIiOiJ4In0.sig":                false,
		"eyJ..sig":                                        false,
		"":                                                false,
	} {
		if got := LooksLikeJWT(in); got != want {
			t.Errorf("LooksLikeJWT(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestReasonOf(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", &RefusalError{Reason: ReasonExpired, Err: errors.New("exp")})
	if ReasonOf(err) != ReasonExpired {
		t.Errorf("ReasonOf = %q", ReasonOf(err))
	}
	if ReasonOf(errors.New("other")) != "" {
		t.Error("ReasonOf of a plain error must be empty")
	}
}
