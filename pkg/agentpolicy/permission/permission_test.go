package permission

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]Rule{
		"shell:git push *":         {Kind: Shell, Pattern: "git push *"},
		"shell:*":                  {Kind: Shell, Pattern: "*"},
		"shell:echo a:b [x] {y} ?": {Kind: Shell, Pattern: "echo a:b [x] {y} ?"},
		"read:**/.env":             {Kind: Read, Pattern: "**/.env"},
		"read:/etc/**":             {Kind: Read, Pattern: "/etc/**"},
		"read:src/*.go":            {Kind: Read, Pattern: "src/*.go"},
		"read:docs/été.md":         {Kind: Read, Pattern: "docs/été.md"},
		"write:~/.ssh/**":          {Kind: Write, Pattern: "~/.ssh/**"},
		"write:backup~":            {Kind: Write, Pattern: "backup~"},
		"mcp:jira/*":               {Kind: MCP, Pattern: "jira/*", Server: "jira", Tool: "*"},
		"mcp:*/delete_*":           {Kind: MCP, Pattern: "*/delete_*", Server: "*", Tool: "delete_*"},
	} {
		got, err := Parse(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got)
		assert.Equal(t, in, got.String(), "round trip")
	}
}

func TestParseRefuses(t *testing.T) {
	for in, msg := range map[string]string{
		"":                   "no kind",
		"git push":           "no kind",
		"Shell:ls":           "unknown kind",
		"web:example.com":    "unknown kind",
		":ls":                "unknown kind",
		"shell:":             "must not be empty",
		"shell: ls":          "start or end with a space",
		"shell:ls ":          "start or end with a space",
		"shell:ls\nrm":       "not printable",
		"shell:ls\x00":       "not printable",
		"shell:\xff":         "not printable",
		"read:/":             "empty segment",
		"read:src/":          "empty segment",
		"read://etc":         "empty segment",
		"read:a//b":          "empty segment",
		"read:../secret":     `".." segments`,
		"read:/a/../b":       `".." segments`,
		"read:./a":           `"." segments`,
		"read:a**/b":         "whole path segment",
		"read:***":           "whole path segment",
		"read:~root/x":       "~ is only allowed",
		"read:/~/x":          "~ is only allowed",
		"read:a/~/x":         "~ is only allowed",
		"read:.env?":         "not allowed in a path",
		"read:[ab]":          "not allowed in a path",
		"read:{a,b}":         "not allowed in a path",
		"read:!a":            "not allowed in a path",
		`write:C:\Users\x`:   "not allowed in a path",
		"mcp:jira":           "mcp:<server>/<tool>",
		"mcp:jira/":          "mcp:<server>/<tool>",
		"mcp:/x":             "plain name or *",
		"mcp:ji*/x":          "plain name or *",
		"mcp:a/b/c":          "mcp:<server>/<tool>",
		"mcp:jira/get issue": "mcp:<server>/<tool>",
		"shell:" + strings.Repeat("a", MaxLength): "longer than",
	} {
		_, err := Parse(in)
		assert.ErrorContains(t, err, msg, "%q", in)
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"shell:a", "read:**/x", "mcp:a/b", "write:~/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if r, err := Parse(s); err == nil && r.String() != s {
			t.Fatalf("%q parsed to %q", s, r)
		}
	})
}
