package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/modelmatch"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/switches"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
)

// The switch to a cheaper model (TAS-115). A budget that is used up can have its
// requests go on with a cheaper model of the same LLM, up to its hard limit
// (budget.Refusal.Downgrades).
//
// The model changes on the native /llm/ route, which every request to a vendor
// takes (the bridges loop back to it, once per failover rung), and before the
// post-auth plugins: they, the allowed models, the filters and the rate limits all
// judge the model that is served. checkBudget then asks the budgets again, for the
// identity and the model the request has by then.

// downgraded is what downgrade did with a request.
type downgraded struct {
	of budget.Session // whom the budgets were asked for
	// from is the model the client asked for, and model the one it gets; they
	// are the same when no budget wanted a switch.
	from, model string
	refusals    []*budget.Refusal // of the budgets that wanted the switch
}

type downgradedKey struct{}

func downgradedFrom(ctx context.Context) *downgraded {
	d, _ := ctx.Value(downgradedKey{}).(*downgraded)
	return d
}

// downgrade gives r the cheaper model its budgets want, once per request. match
// finds the request's coding agent, as in Middleware. It refuses nothing: what it
// leaves alone, checkBudget refuses.
func (p *Proxy) downgrade(w http.ResponseWriter, r *http.Request, agent agentident.Agent, match *agentident.Matcher) *http.Request {
	if p == nil {
		return r
	}
	source, ok := p.budgetService.(budget.DowngradeSource)
	if !ok || !source.AnyBudgetDowngrades() || downgradedFrom(r.Context()) != nil {
		return r
	}
	app, _ := r.Context().Value("app").(*models.App)
	llm := p.nativeLLM(r)
	if app == nil || llm == nil {
		return r
	}
	at, own, ok := p.requestModel(r, llm)
	// A model the client may not use is refused, not switched.
	if !ok || !modelmatch.Allowed(llm.AllowedModels, own) {
		return r
	}
	seen := r
	if agentident.CallFrom(r.Context()) == nil {
		seen = withAgentCall(r, agent, match)
	}
	d := &downgraded{of: budgetSession(seen, app), from: own, model: own}
	passed, err := p.askBudgets(seen.WithContext(budget.WithoutCount(seen.Context())), app, llm)
	if err != nil {
		return r
	}
	cheaper, err := p.cheaperModel(llm, passed, own)
	if err != nil {
		return r
	}
	if cheaper != "" {
		if !at.set(r, cheaper) {
			return r
		}
		d.model = cheaper
		d.refusals, _ = downgradesOf(passed)
		setServedHeaders(w, llmAttempt{slug: llmSlugOf(r), model: cheaper})
	}
	return r.WithContext(context.WithValue(r.Context(), downgradedKey{}, d))
}

// nativeLLM is the LLM of a request on the native route, nil for any other.
func (p *Proxy) nativeLLM(r *http.Request) *models.LLM {
	slug := llmSlugOf(r)
	if slug == "" || r.Method != http.MethodPost || hasTraversalSegment(r.URL.Path) {
		return nil
	}
	llm, _ := p.GetLLM(slug)
	return llm
}

func llmSlugOf(r *http.Request) string {
	_, slug, _, ok := splitNativePath(r.URL.Path)
	if !ok {
		return ""
	}
	return slug
}

// checkDowngrades refuses r for the first of refusals, which want a cheaper
// model, unless it has that model or one that is no dearer. It returns the switch
// that was made, nil for none.
//
// A request that downgrade left alone a moment ago, as nothing was used up, goes
// on: the spend that came in between counts for the next one.
func (p *Proxy) checkDowngrades(r *http.Request, app *models.App, llm *models.LLM, refusals []*budget.Refusal) (*downgraded, error) {
	d := downgradedFrom(r.Context())
	own := requestedModel(r)
	if own == "" { // no model validation on this route
		var ok bool
		if _, own, ok = p.requestModel(r, llm); !ok {
			return nil, refusals[0]
		}
	} else if _, ok := textModelAt(r, llm); !ok {
		return nil, refusals[0]
	}
	cheaper, err := p.cheaperModel(llm, refusals, own)
	switch {
	case err != nil:
		return nil, err
	case cheaper != "" && (d == nil || d.model != own || d.of != budgetSession(r, app)):
		return nil, refusals[0]
	case d == nil || d.from == own || d.model != own:
		return nil, nil
	}
	return d, nil
}

// cheaperModel is the model that refusals want for a request with the model own,
// "" when own can stay as it is cheaper. Models are compared by their price per
// output token, then per input token. Of several at the same price it is the first
// by name, so that every gateway takes the same. The error is the refusal of a
// budget whose model cannot serve on llm: it is not allowed there, or has no
// price, without which its spend would never reach the hard limit.
func (p *Proxy) cheaperModel(llm *models.LLM, refusals []*budget.Refusal, own string) (string, error) {
	var best *models.ModelPrice
	var model string
	for _, r := range refusals {
		if !r.Downgrades() {
			continue
		}
		price := p.priceOf(llm, r.Model)
		if price == nil || !modelmatch.Allowed(llm.AllowedModels, r.Model) {
			return "", r
		}
		if best == nil || cmp.Or(comparePrices(price, best), strings.Compare(r.Model, model)) < 0 {
			best, model = price, r.Model
		}
	}
	if best == nil || model == own {
		return "", nil
	}
	if o := p.priceOf(llm, own); o != nil && comparePrices(o, best) < 0 {
		return "", nil
	}
	return model, nil
}

// comparePrices orders prices by output token, then by input token.
func comparePrices(a, b *models.ModelPrice) int {
	return cmp.Or(cmp.Compare(a.CPT, b.CPT), cmp.Compare(a.CPIT, b.CPIT))
}

// priceFinder is implemented by gateway services that look a price up without
// storing anything for a model that has none.
type priceFinder interface {
	FindModelPrice(modelName, vendor string) (*models.ModelPrice, error)
}

// maxPricedName is longer than any model identifier: a Bedrock ARN has at most
// 2048 characters.
const maxPricedName = 2048

// priceOf is the price a request with model is recorded at, as priceForExchange
// finds it. It is nil when the price of an output or an input token is not known:
// 0 would compare as the cheapest. The client chooses the name, so looking it up
// stores nothing.
func (p *Proxy) priceOf(llm *models.LLM, model string) *models.ModelPrice {
	f, ok := p.gatewayService.(priceFinder)
	if !ok || len(model) > maxPricedName {
		return nil
	}
	names := []string{model}
	if llm.Vendor == models.BEDROCK {
		names = append(names, bedrockVendor.PricingModelIDs(model)...)
	}
	for _, name := range names {
		price, err := f.FindModelPrice(name, string(llm.Vendor))
		if err != nil || price == nil || unpriced(price) {
			continue
		}
		if price.CPT <= 0 || price.CPIT <= 0 {
			return nil
		}
		return price
	}
	return nil
}

// budgetsAllow reports whether the budgets of app would serve model on llm, for a
// failover rung: an error is why they would not.
func (p *Proxy) budgetsAllow(app *models.App, llm *models.LLM, model string) error {
	c, ok := p.budgetService.(budget.LogOnlyChecker)
	if !ok {
		_, _, err := p.budgetService.CheckBudget(app, llm)
		return err
	}
	passed, err := c.CheckBudgetLogOnly(app, llm)
	if err != nil {
		return err
	}
	_, err = p.cheaperModel(llm, passed, model)
	return err
}

// modelAt is where a request names its model.
type modelAt int

const (
	modelInBody   modelAt = iota + 1 // "model"
	modelInGoogle                    // .../models/{model}:{method}
	// modelInBedrock is /model/{modelId}/{operation}; for the invoke
	// operations the body is of the model's provider.
	modelInBedrock
	modelInBedrockInvoke
	modelInVertexPartner // modelInGoogle with a body of the model's publisher
)

// textModelAt says where a request that generates text (or counts the tokens of
// one) names its model; false for any other request.
func textModelAt(r *http.Request, llm *models.LLM) (modelAt, bool) {
	_, _, rest, ok := splitNativePath(r.URL.Path)
	if !ok {
		return 0, false
	}
	path := rest
	if endpoint, err := url.Parse(switches.UpstreamEndpoint(llm)); err == nil {
		path = canonicalVendorPath(endpoint.Path, rest)
	}
	op := path[strings.LastIndexAny(path, "/:")+1:]
	switch llm.Vendor {
	case models.OPENAI, models.MOCK_VENDOR, models.OLLAMA, models.HUGGINGFACE:
		if llm.Vendor == models.OLLAMA && (path == "/api/chat" || path == "/api/generate") {
			return modelInBody, true
		}
		return modelInBody, slices.Contains([]string{
			"/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/responses/compact", "/v1/responses/input_tokens",
		}, path)
	case models.ANTHROPIC:
		return modelInBody, path == "/v1/messages" || path == "/v1/messages/count_tokens"
	case models.GOOGLEAI, models.VERTEX:
		if strings.Count(path, "/models/") != 1 {
			return 0, false
		}
		switch op {
		case "generateContent", "streamGenerateContent", "countTokens":
			return modelInGoogle, !strings.Contains(path, "/publishers/") || strings.Contains(path, "/publishers/google/")
		case "rawPredict", "streamRawPredict":
			return modelInVertexPartner, strings.Contains(path, "/publishers/anthropic/")
		}
	case models.BEDROCK:
		if strings.Count(path, "/model/") != 1 {
			return 0, false
		}
		switch op {
		case "converse", "converse-stream":
			return modelInBedrock, true
		case "invoke", "invoke-with-response-stream":
			return modelInBedrockInvoke, true
		}
	}
	return 0, false
}

// requestModel is the model r names, and where. ok is false when a cheaper one
// cannot take its place.
func (p *Proxy) requestModel(r *http.Request, llm *models.LLM) (at modelAt, model string, ok bool) {
	if at, ok = textModelAt(r, llm); !ok {
		return 0, "", false
	}
	// limitRequestBody leaves the bodies of native operations to their handler,
	// which comes later.
	if nr, native := p.resolveNative(r); native && r.Body != nil {
		r.Body = &cappedBody{ReadCloser: r.Body, limit: p.config.nativeBodyLimit(nr.match.Op)}
	}
	body, err := keptBody(r)
	if err != nil {
		return 0, "", false
	}
	extract, ok := p.modelValidator.extractors[strings.ToLower(string(llm.Vendor))]
	if !ok {
		return 0, "", false
	}
	model, err = extract(r, body)
	return at, model, err == nil && model != ""
}

// keptBody returns r's body, which r keeps.
func keptBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(r.Body)
	rest := r.Body
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		// The next reader gets the error too.
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), errorReader{err}), rest}
		return nil, err
	}
	_ = rest.Close()
	return body, nil
}

type errorReader struct{ err error }

func (e errorReader) Read([]byte) (int, error) { return 0, e.err }

// set gives r the model, and reports whether it could.
func (at modelAt) set(r *http.Request, model string) bool {
	if at == modelInBody {
		return setBodyModel(r, model)
	}
	// In a path, these would lead to another endpoint of the vendor.
	if slices.ContainsFunc(strings.Split(model, "/"), func(s string) bool { return s == "." || s == ".." }) {
		return false
	}
	escaped := r.URL.EscapedPath()
	var from, to int
	switch at {
	case modelInGoogle, modelInVertexPartner:
		if strings.ContainsAny(model, "/:") || at == modelInVertexPartner != strings.HasPrefix(model, "claude") {
			return false
		}
		i := strings.LastIndex(escaped, "/models/")
		if i < 0 {
			return false
		}
		from = i + len("/models/")
		n := strings.IndexByte(escaped[from:], ':')
		if n < 0 {
			return false // the ":" is escaped
		}
		to = from + n
	default:
		if at == modelInBedrockInvoke {
			own := bedrockProvider(ExtractBedrockModelIDFromPath(escaped))
			if own == "" || own != bedrockProvider(model) {
				return false
			}
		}
		i := strings.LastIndex(escaped, "/model/")
		to = strings.LastIndexByte(escaped, '/')
		from = i + len("/model/")
		if i < 0 || to <= from {
			return false
		}
	}
	path := escaped[:from] + url.PathEscape(model) + escaped[to:]
	plain, err := url.PathUnescape(path)
	if err != nil {
		return false
	}
	r.URL.Path, r.URL.RawPath = plain, path
	return true
}

func setBodyModel(r *http.Request, model string) bool {
	body, err := keptBody(r)
	if err != nil {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return false
	}
	for k := range fields {
		if strings.EqualFold(k, "model") {
			delete(fields, k) // a vendor may read another spelling
		}
	}
	if fields["model"], err = json.Marshal(model); err != nil {
		return false
	}
	out, ok := encodeBody(fields)
	if !ok {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(out))
	r.ContentLength = int64(len(out))
	r.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return true
}

// bedrockProvider is the provider in a Bedrock model identifier, "" when the
// identifier does not say.
func bedrockProvider(id string) string {
	names := bedrockVendor.PricingModelIDs(id)
	if len(names) > 0 {
		id = names[len(names)-1]
	}
	provider, _, ok := strings.Cut(id, ".")
	if !ok || strings.ContainsAny(provider, ":/") {
		return ""
	}
	return provider
}

// downgradesOf are the refusals in passed that want a cheaper model.
func downgradesOf(passed []*budget.Refusal) (downgrades, logOnly []*budget.Refusal) {
	for _, r := range passed {
		if r.Downgrades() {
			downgrades = append(downgrades, r)
		} else {
			logOnly = append(logOnly, r)
		}
	}
	return downgrades, logOnly
}
