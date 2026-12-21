package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// TAS-84 znqr.25: the Studio preview (delegation.Preview over the App's
// grants, as GET /apps/{id}/effective-permissions serves it) and the
// gateway's enforcement agree, for every combination of what the App is
// granted and what the user is entitled to: LLMs fast and big, datasource
// docs, tool search and Model Router smart (which reaches deep, an LLM
// neither holds directly). A resource the preview leaves out (the App does
// not hold it) is refused at the gateway too.
func TestDelegationPreviewMatchesEnforcement(t *testing.T) {
	f := newDelegationFixture(t)
	deep := &models.LLM{ID: 6, Name: "Deep"}
	f.p.llms["deep"], f.p.llmsByID[6] = deep, deep
	f.p.SetRouteResolver(&fakeResolver{
		ref:    RouterRef{Kind: RouterKindModel, ID: 7, Slug: "smart"},
		routes: map[string]fakeRoute{"deep": {llmID: 6}},
	})
	fast, big := *f.p.llms["fast"], *f.p.llms["big"]
	docs := models.Datasource{Name: "Docs"}
	docs.ID = 5
	search := models.Tool{Name: "Search"}
	search.ID = 11
	smart := models.ModelRouter{Name: "Smart"}
	smart.ID = 7

	type resource struct {
		kind delegation.Kind
		id   uint
	}
	all := []resource{{delegation.KindLLM, 1}, {delegation.KindLLM, 2}, {delegation.KindDatasource, 5}, {delegation.KindTool, 11}, {delegation.KindModelRouter, 7}}

	// allowed is the gateway's answer for an agent of app acting for a
	// user entitled to e, reaching r: the App's rules, then the policy.
	allowed := func(app *models.App, e *delegation.Entitlements, r resource) bool {
		f.svc.ents[42] = e
		serve := func(req *http.Request) bool {
			id := &AuthIdentity{Method: AuthMethodToken, Delegated: true}
			id.AppID, id.UserID = 9, 42
			req = req.WithContext(WithAuthIdentity(context.WithValue(req.Context(), "app", app), id))
			if r.kind == delegation.KindTool {
				if !appHasTool(app, r.id) {
					return false
				}
				req = req.WithContext(context.WithValue(req.Context(), "tool", &search))
			} else if !f.cv.targetAllowed(req, app, targetFromPath(req.URL.Path)) {
				return false
			}
			status, _ := f.enforce(req)
			return status == 0
		}
		switch r.kind {
		case delegation.KindLLM:
			slug := map[uint]string{1: "fast", 2: "big"}[r.id]
			return serve(httptest.NewRequest(http.MethodPost, "/llm/rest/"+slug+"/v1/chat/completions", nil))
		case delegation.KindDatasource:
			return serve(httptest.NewRequest(http.MethodPost, "/datasource/docs", nil))
		case delegation.KindTool:
			return serve(httptest.NewRequest(http.MethodPost, "/tools/search/mcp", nil))
		case delegation.KindModelRouter:
			// The outer hop routes, the inner hop serves the pick.
			outer := httptest.NewRequest(http.MethodPost, "/ai/smart/v1/chat/completions", nil)
			ctx := context.WithValue(outer.Context(), "app", app)
			ctx = context.WithValue(ctx, delegatedEntitlementsKey{}, e)
			if _, _, err := f.p.resolveRoute(outer.WithContext(ctx), RouterRef{Kind: RouterKindModel, ID: 7, Slug: "smart"}, "deep", nil); err != nil {
				return false
			}
			return serve(markRouter(httptest.NewRequest(http.MethodPost, "/llm/call/deep/v1/chat/completions", nil), f.p))
		}
		return false
	}

	for grants := 0; grants < 1<<len(all); grants++ {
		app := &models.App{ID: 9}
		for i, r := range all {
			if grants&(1<<i) == 0 {
				continue
			}
			switch r.kind {
			case delegation.KindLLM:
				app.LLMs = append(app.LLMs, map[uint]models.LLM{1: fast, 2: big}[r.id])
			case delegation.KindDatasource:
				app.Datasources = append(app.Datasources, docs)
			case delegation.KindTool:
				app.Tools = append(app.Tools, search)
			case delegation.KindModelRouter:
				app.ModelRouters = append(app.ModelRouters, smart)
			}
		}
		for ents := 0; ents < 1<<len(all); ents++ {
			e := &delegation.Entitlements{}
			for i, r := range all {
				if ents&(1<<i) == 0 {
					continue
				}
				switch r.kind {
				case delegation.KindLLM:
					e.LLMs = append(e.LLMs, r.id)
				case delegation.KindDatasource:
					e.Datasources = append(e.Datasources, r.id)
				case delegation.KindTool:
					e.Tools = append(e.Tools, r.id)
				case delegation.KindModelRouter:
					e.ModelRouters = append(e.ModelRouters, r.id)
				}
			}
			e.Normalize()
			previewed := map[resource]bool{}
			for _, p := range delegation.Preview(services.GrantedResources(app), e) {
				previewed[resource{p.Kind, p.ID}] = p.Effective
			}
			for _, r := range all {
				want := previewed[r] // absent: the App does not hold it
				assert.Equal(t, want, allowed(app, e, r), "grants %05b, entitlements %05b, %s %d", grants, ents, r.kind, r.id)
			}
		}
	}
}
