package helpers

import "testing"

func TestTruncateRunes(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"empty", "", 5, ""},
		{"fits", "hello", 10, "hello"},
		{"exact length", "héllo", 5, "héllo"},
		{"truncated", "abcdef", 3, "abc"},
		{"truncated multi-byte", "héllo wörld", 7, "héllo w"},
		{"cut after a multi-byte rune", "日本語テキスト", 2, "日本"},
		{"zero max", "abc", 0, ""},
		{"negative max", "abc", -1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TruncateRunes(tt.in, tt.max); got != tt.want {
				t.Errorf("TruncateRunes(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
			}
		})
	}
}
