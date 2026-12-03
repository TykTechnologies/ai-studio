package helpers

// TruncateRunes shortens s to at most max runes, so multi-byte characters
// are never cut in half. A string that already fits is returned unchanged,
// and a max below 1 gives the empty string.
func TruncateRunes(s string, max int) string {
	if max < 1 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
