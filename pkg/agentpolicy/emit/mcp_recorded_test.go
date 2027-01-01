package emit_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/claudecode"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/codex"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/opencode"
)

// A server that the policy sets up and also denies is set up while the lists
// only record. The preview says so, since it is left out once they are enforced.
func TestRequiredAndDenied_LogOnly(t *testing.T) {
	const later, left = "The server a is set up, although the policy also denies it", "The server a is left out, because the policy also denies it."
	for _, e := range []emit.Emitter{claudecode.Emitter{}, codex.Emitter{}, opencode.Emitter{}} {
		for mode, want := range map[string]string{"": left, `"mode":"log_only",`: later} {
			for _, deny := range []string{`{"name":"a"}`, `{"url":"https://a.corp/*"}`} {
				t.Run(fmt.Sprintf("%s/%s%s", e.Name(), mode, deny), func(t *testing.T) {
					in := input(t, `{"schema_version":1,"mcp":{"enforcement":"default",`+mode+`"deny":[`+deny+`],"required":[{"name":"a","url":"https://a.corp/mcp"},{"name":"b","url":"https://b.corp/mcp"}]}}`, e.Versions())
					in.AgentType, in.Delivery, in.AgentSlug = e.AgentType(), emit.Machine, models.AgentTypeSlug(e.AgentType())
					in.StudioURL, in.SignInURL = "https://studio.example.com", "https://studio.example.com"+emit.SignInPath+"/"+in.AgentSlug
					res, err := registry(t, e).Compile(in)
					require.NoError(t, err)
					files, messages := "", ""
					for _, f := range res.Files {
						files += string(f.Content)
					}
					for _, w := range res.Warnings {
						if w.Field == "mcp.required" {
							messages += w.Message + "\n"
						}
					}
					assert.Contains(t, files, "https://b.corp/mcp")
					assert.Contains(t, messages, want)
					assert.NotContains(t, messages, "The server b")
					if want == later {
						assert.Contains(t, files, "https://a.corp/mcp")
						assert.NotContains(t, messages, left)
					} else {
						assert.NotContains(t, files, "https://a.corp/mcp")
						assert.NotContains(t, messages, later)
					}
				})
			}
		}
	}
}
