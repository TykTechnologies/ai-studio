package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// handedOffMismatchKey is the context key of the flag the outer hop handed
// off: a string, "" when it found nothing to flag.
type handedOffMismatchKey struct{}

// checkAgentType applies the project's expected agent types (TAS-107) to an
// LLM request: one of another type, or of none, gets a flag on its chat
// record, and a verified other type is refused when the project says so (403
// agent_type_not_expected). It reports whether it answered the request.
//
// It runs once a request, after everything that sets the agent type: the inner
// hop of the /ai/ loopback, and each LLM it tries, goes by the outer hop's
// decision.
func (cv *CredentialValidator) checkAgentType(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	ctx := r.Context()
	flag, decided := ctx.Value(handedOffMismatchKey{}).(string)
	if !decided {
		p, _ := projectResolvedFrom(ctx)
		if p.res == nil || projectFreePath(r.URL.Path) {
			return r, false
		}
		var t *authidentity.AgentType
		if id := AuthIdentityFromContext(ctx); id != nil {
			t = id.AgentType
		}
		mismatch, refuse := p.res.AgentTypes.Check(t)
		if refuse {
			cv.refuseAgentType(w, r, p.res.BudgetCode, t.ID)
			return r, true
		}
		flag = string(mismatch)
	}
	if flag == "" {
		return r, false
	}
	return r.WithContext(agentident.WithMismatch(ctx, flag)), false
}

// refuseAgentType answers the refusal, and records it as other policy blocks
// are: as a proxy log, which the compliance events are read from.
func (cv *CredentialValidator) refuseAgentType(w http.ResponseWriter, r *http.Request, project, agentType string) {
	pe := projects.ErrAgentTypeNotExpected.WithMessage(fmt.Sprintf("project %q does not accept requests from %s", project, agentType))
	if app, _ := r.Context().Value("app").(*models.App); app != nil {
		body, _ := json.Marshal(map[string]string{"error": string(pe.Code), "detail": pe.Message})
		blocked := true
		analytics.RecordProxyLog(r.Context(), &models.ProxyLog{
			AppID:          app.ID,
			UserID:         app.UserID,
			ResponseCode:   pe.Status,
			TimeStamp:      time.Now(),
			Vendor:         "auth",
			ResponseBody:   string(body),
			Blocked:        &blocked,
			BlockType:      models.ViolationPolicyViolation,
			GatewayRefused: refusedByGateway(),
		})
	}
	cv.refuseProject(w, r, pe)
}
