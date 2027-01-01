package emit_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/claudecode"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/codex"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/copilot"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/gemini"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/opencode"
)

// What becomes of a locked entry.
const (
	enforced = "enforced"
	refused  = "refused" // the agent has rules of that kind, and none for this entry
	warned   = "warned"  // the agent has no rules of that kind, or weaker ones
)

// Common entries of a policy, locked, in each agent.
func TestLockedEntries(t *testing.T) {
	type outcome struct{ claude, codex, openCode, copilot, gemini string }
	all := outcome{enforced, enforced, enforced, enforced, enforced}
	notCodex := outcome{enforced, warned, enforced, enforced, enforced}
	tools := outcome{enforced, warned, enforced, warned, refused}
	codexRefuses := outcome{enforced, refused, enforced, enforced, enforced}
	for _, tc := range []struct {
		field   emit.Field
		want    outcome
		entries []string // each on its own
	}{
		{"permissions.deny", all, []string{
			"shell:rm -rf *", "shell:rm -rf /", "shell:sudo *", "shell:git push --force *", "shell:curl *", "shell:chmod 777 *",
			"read:**/.env", "read:**/.env.*", "read:.env", "read:**/secrets/**", "read:**/*.pem", "read:~/.ssh/**", "read:~/.aws/**", "read:/etc/shadow",
		}},
		{"permissions.ask", all, []string{
			"shell:git push *", "shell:npm publish *", "shell:docker *", "shell:kubectl delete *", "shell:terraform apply *",
		}},
		{"permissions.deny", codexRefuses, []string{"shell:rm -rf ~", "shell:git push * --force*", "shell:*", "read:/**/id_rsa"}},
		{"permissions.ask", codexRefuses, []string{"shell:*"}},
		{"permissions.deny", outcome{enforced, refused, refused, enforced, enforced}, []string{"shell:curl * | sh"}},
		{"permissions.deny", notCodex, []string{
			"write:**/.env", "write:/etc/**", "write:.github/workflows/**", "write:~/.ssh/**",
		}},
		{"permissions.deny", tools, []string{"mcp:github/delete_*", "mcp:*/delete_*"}},
		{"permissions.ask", notCodex, []string{"read:**/.env", "write:**", "write:.github/workflows/**", "write:package.json"}},
		{"permissions.ask", tools, []string{"mcp:github/create_*"}},
		{"permissions.ask", outcome{enforced, warned, refused, enforced, enforced}, []string{"read:~/**"}},
		{"permissions.ask", outcome{enforced, warned, refused, warned, enforced}, []string{"mcp:*/*"}},
		{"mcp.deny", outcome{warned, warned, warned, warned, warned}, []string{`"deny":[{"name":"evil"}]`}},
		{"mcp.deny", outcome{warned, warned, warned, warned, refused}, []string{`"deny":[{"name":"claude.ai Slack"}]`}},
		// Every other server is blocked.
		{"mcp.deny", all, []string{
			`"allow":[],"deny":[{"url":"https://evil.example.com/*"}]`,
			`"allow":[{"name":"wiki"}],"deny":[{"name":"evil"}]`,
			`"allow":[{"name":"wiki"}],"deny":[{"name":"claude.ai Slack"}]`,
		}},
		{"mcp.deny", outcome{refused, all.codex, all.openCode, refused, enforced}, []string{`"allow":[{"url":"https://a.example.com/*"}],"deny":[{"url":"https://evil.example.com/${HOME}"}]`}},
		{"mcp.deny", outcome{enforced, warned, warned, enforced, warned}, []string{
			`"deny":[{"url":"https://evil.example.com/*"}]`, `"allow":[{"name":"wiki"}],"deny":[{"url":"https://evil.example.com/*"}]`, `"deny":[{"command":["npx","evil"]}]`,
		}},
		{"models.allow", outcome{enforced, warned, warned, warned, warned}, []string{`"allow":["claude-opus-5-6"]`}},
		{"models.deny", outcome{enforced, warned, warned, warned, warned}, []string{`"deny":["claude-opus-5-6"]`}},
		{"models.allow", outcome{refused, warned, warned, warned, warned}, []string{`"allow":["best"]`}},
		{"models.deny", outcome{refused, warned, warned, warned, warned}, []string{`"deny":["best"]`}},
	} {
		for _, entry := range tc.entries {
			section, list, _ := strings.Cut(string(tc.field), ".")
			body := entry
			if section == "permissions" {
				rule, err := json.Marshal(entry)
				require.NoError(t, err)
				body = fmt.Sprintf(`"%s":[%s]`, list, rule)
			}
			policy := func(enforcement string) string {
				return fmt.Sprintf(`{"schema_version":1,"%s":{"enforcement":"%s",%s}}`, section, enforcement, body)
			}
			openCode, geminiCLI := tc.want.openCode, tc.want.gemini
			if geminiCLI == enforced && (strings.HasPrefix(entry, "read:") || strings.HasPrefix(entry, "write:")) {
				geminiCLI = warned // also
			}
			if openCode == enforced && (strings.HasPrefix(entry, "read:") || strings.HasPrefix(entry, "write:")) {
				openCode = warned // its file rules are for its file tools only
			}
			for e, want := range map[emit.Emitter]string{
				claudecode.Emitter{}: tc.want.claude, codex.Emitter{}: tc.want.codex, opencode.Emitter{}: openCode, copilot.Emitter{}: tc.want.copilot, gemini.Emitter{}: geminiCLI,
			} {
				for _, d := range []emit.Delivery{emit.Machine, emit.Served} {
					if e.Capabilities(d) == nil {
						continue
					}
					t.Run(fmt.Sprintf("%s/%s/%s/%s", e.Name(), d, tc.field, entry), func(t *testing.T) {
						slug := models.AgentTypeSlug(e.AgentType())
						compile := func(enforcement string) (*emit.Result, error) {
							in := input(t, policy(enforcement), e.Versions())
							in.AgentType, in.Delivery, in.AgentSlug = e.AgentType(), d, slug
							in.StudioURL, in.SignInURL = "https://studio.example.com", "https://studio.example.com"+emit.SignInPath+"/"+slug
							return registry(t, e).Compile(in)
						}
						_, err := compile("default")
						assert.NoError(t, err, "only a locked section is refused")
						res, err := compile("lock")
						if want == refused {
							assert.ErrorContains(t, err, "the policy locks entries that "+e.AgentType()+" cannot enforce. "+string(tc.field)+": ")
							if section == "permissions" {
								assert.ErrorContains(t, err, entry)
							}
							assert.ErrorContains(t, err, "assign a separate pack to this agent type")
							return
						}
						require.NoError(t, err)
						open := slices.ContainsFunc(res.Warnings, func(w emit.Warning) bool {
							// What is different on one platform is in the tests of the emitter.
							if w.Field != tc.field || w.Code != emit.WarnNotEnforced || w.Platform != "" {
								return false
							}
							assert.Regexp(t, "can still (do|add)", w.Message)
							return true
						})
						assert.Equal(t, want == warned, open, "%+v", res.Warnings)
					})
				}
			}
		}
	}
}
