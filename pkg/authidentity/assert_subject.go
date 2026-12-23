package authidentity

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HintMode is what a gateway does with an on-behalf-of hint
// (X-Tyk-User-Id, contract rule R9) the caller may not give.
type HintMode string

const (
	// HintIgnore serves the request; the hint is recorded as declared.
	HintIgnore HintMode = "ignore"
	// HintReject refuses it with on_behalf_of_not_permitted.
	HintReject HintMode = "reject"
)

// maxSubjectPattern is the longest subject pattern, in bytes.
const maxSubjectPattern = 1024

// NormalizeSubjectPattern checks the pattern of the subjects an Agent may
// assert and returns it as stored. It is a comma-separated list of exact
// values and "*@domain" entries; empty allows any value. A pattern that is
// not empty never becomes empty: it is an error, as it would allow anyone.
func NormalizeSubjectPattern(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if len(s) > maxSubjectPattern {
		return "", fmt.Errorf("at most %d bytes", maxSubjectPattern)
	}
	if !utf8.ValidString(s) || strings.ContainsFunc(s, unicode.IsControl) {
		return "", fmt.Errorf("control characters are not allowed")
	}
	entries := strings.Split(s, ",")
	for i, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			return "", fmt.Errorf("an entry is empty")
		}
		if strings.Contains(e, "*") {
			domain, ok := strings.CutPrefix(e, "*@")
			if !ok || domain == "" || strings.ContainsAny(domain, "*@") {
				return "", fmt.Errorf("%q: use an exact value or *@domain", e)
			}
		}
		entries[i] = e
	}
	return strings.Join(entries, ","), nil
}

// SubjectPatternPermits reports whether subject matches pattern (see
// NormalizeSubjectPattern). Upper and lower case of ASCII letters are the
// same; no other characters are folded, so that none of Unicode's
// look-alikes matches a letter. "*@domain" needs exactly one "@", with
// something before it.
func SubjectPatternPermits(pattern, subject string) bool {
	if subject == "" {
		return false
	}
	if pattern == "" {
		return true
	}
	for e := range strings.SplitSeq(pattern, ",") {
		if domain, ok := strings.CutPrefix(e, "*@"); ok {
			local, got, found := strings.Cut(subject, "@")
			if found && local != "" && domain != "" && equalFoldASCII(domain, got) {
				return true
			}
			continue
		}
		if e != "" && equalFoldASCII(e, subject) {
			return true
		}
	}
	return false
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
