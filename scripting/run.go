package scripting

import (
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// RunScript executes a filter script and converts any panic raised by the
// script engine into an ordinary error.
//
// Tengo panics instead of returning an error for faults it does not model —
// integer divide by zero being the common one. Filter scripts run on the
// caller's own goroutine, so an unrecovered panic unwinds through the HTTP
// handler and takes down the whole process: the AI Studio API server, or a
// gateway serving every other tenant's traffic. Recovering here means each
// call site's existing error handling applies instead, so a malformed script
// costs one failed request rather than the process.
//
// The build-tagged runScript implementations hold the actual behaviour: a
// pass-through in CE, the Tengo VM in enterprise builds.
func (sr *ScriptRunner) RunScript(input *ScriptInput, serviceRef services.ServiceInterface) (output *ScriptOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("filter script panicked, converting to error",
				"panic", r,
				"stack", string(debug.Stack()))
			output = nil
			err = fmt.Errorf("script panic: %v", r)
		}
		stripReservedEventKeys(output)
	}()

	if input != nil && input.Scope == nil {
		// A copy: call sites reuse one input for every filter in a chain,
		// and each filter has its own scope.
		scoped := *input
		scoped.Scope = sr.scope(input, serviceRef)
		input = &scoped
	}
	return sr.runScript(input, serviceRef)
}

// defaultWorkspacer is the part of *services.Service that names the Default
// Workspace; the gateway's service has none.
type defaultWorkspacer interface {
	DefaultWorkspaceID() (uint, error)
}

// ToolPrivacyScoreKey is the script Context key of a tool filter's tool
// privacy score, which floors the privacy score of the LLMs tyk.llm may call
// from the script: a tool's data goes only to an LLM cleared for it, also
// where no LLM is involved (a REST or MCP tool call).
const ToolPrivacyScoreKey = "tool_privacy_score"

// scope is the ScriptScope of a run whose caller set none: the runner's
// filter and its Workspace, the request's LLM from the call site's llm_id,
// and a floor from a tool filter's tool_privacy_score (call sites build
// Context in Go; a script cannot change it).
func (sr *ScriptRunner) scope(input *ScriptInput, serviceRef services.ServiceInterface) *ScriptScope {
	s := &ScriptScope{
		RequestLLMID:    contextUint(input.Context, "llm_id"),
		MinPrivacyScore: int(contextUint(input.Context, ToolPrivacyScoreKey)),
	}
	if dw, ok := serviceRef.(defaultWorkspacer); ok {
		if id, err := dw.DefaultWorkspaceID(); err == nil {
			s.DefaultWorkspaceID = id
		}
	}
	var ws uint
	if sr.filter != nil {
		s.FilterID = sr.filter.ID
		ws = sr.filter.WorkspaceID
	}
	s.WorkspaceID = models.EffectiveWorkspaceID(ws, s.DefaultWorkspaceID)
	return s
}

// ReservedEventKeys are the compliance event metadata keys only the
// guardrail runner sets: consumers trust them to describe a guardrail
// filter's own verdict (the filter to soften, the alert topic to publish,
// the exception or judge that changed it, whether App owners may see it).
// A script filter's events are free-form, so these keys are removed from
// them; a script cannot pass its event off as another filter's. segments is
// among them because the UI reads segments[].exception and
// segments[].template, and only top-level keys are removed.
var ReservedEventKeys = []string{FilterIDKey, "alert", "alerts", "exception", "exceptions", "exception_id", "judge", "shadow", "segments", models.ComplianceToolRefsKey, OwnerVisibleKey, LogOnlyKey, WouldBeActionKey, NotCheckedKey}

// stripReservedEventKeys removes ReservedEventKeys from a script filter's
// compliance events.
func stripReservedEventKeys(out *ScriptOutput) {
	if out == nil {
		return
	}
	for i := range out.ComplianceEvents {
		for _, k := range ReservedEventKeys {
			delete(out.ComplianceEvents[i].Metadata, k)
		}
	}
}
