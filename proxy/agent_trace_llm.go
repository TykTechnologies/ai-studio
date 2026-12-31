package proxy

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/extract"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

// goAnalyzeFor is goAnalyze for the analysis of a request's response: it
// runs fn in the request's aistudio.analyze span, and holds the agent
// tracing recorder open (Recorder.Hold) until fn has run, since the analysis
// runs after the handler returned. With tracing off it is goAnalyze.
func (p *Proxy) goAnalyzeFor(r *http.Request, fn func()) {
	fn = inAnalyzeSpan(r.Context(), fn)
	rec := agenttrace.From(r.Context())
	if rec == nil {
		p.goAnalyze(fn)
		return
	}
	release := rec.Hold()
	p.goAnalyze(func() {
		defer release()
		fn()
	})
}

// noteFirstToken records the time to first token on the request's capture.
func noteFirstToken(r *http.Request, ttft time.Duration) {
	if rec := agenttrace.From(r.Context()); rec != nil {
		rec.Update(func(ev *agenttrace.Event) {
			if ev.TTFT == 0 {
				ev.TTFT = ttft
			}
		})
	}
}

// markModelCall makes ev an llm_inference span and puts the gateway's request
// id on it, the one the call's proxy log and usage record have (TAS-138). It
// never mints one: with no id in ctx the span has none.
func markModelCall(ctx context.Context, ev *agenttrace.Event) {
	ev.Kind = agenttrace.KindLLMInference
	setRequestID(ev, requestid.FromContext(ctx))
}

// setRequestID puts id on ev, unless it is not one of the gateway's.
func setRequestID(ev *agenttrace.Event, id string) {
	if !requestid.Valid(id) {
		return
	}
	if ev.Attributes == nil {
		ev.Attributes = map[string]string{}
	}
	ev.Attributes[agenttrace.AttrRequestID] = id
}

// captureLLM completes the request's llm_inference capture (spec §3.2) on
// the analytics goroutine, after the response was sent: the extraction
// library parses the bodies here, never on the request path (§10). Usage
// and cost are copied from the chat record the analytics just built, never
// computed again. The bodies go to the content pipeline through CaptureRaw;
// the capture sees them before the ProxyLog's truncation and DontLogBodies,
// because what may be kept is the content pipeline's decision. A streamed
// response comes with the dialect it was relayed in, which names the request's
// format too: r may be the upstream request, whose path does not tell it.
// Without a dialect the format is taken from r, which must then be the client's.
func captureLLM(r *http.Request, llm *models.LLM, app *models.App, status int, record *models.LLMChatRecord, reqBody, respBody []byte, streamed bool, dialect streamDialect) {
	rec := agenttrace.From(r.Context())
	if rec == nil || llm == nil {
		return
	}
	reqBody = captureRequestBody(r.Context(), reqBody)
	fp := agenttrace.CurrentFingerprinter()
	format := string(dialect)
	if format == "" {
		format = requestFilterFormatFor(r, llm)
	}
	var x agenttrace.Extracts
	var serverTools int
	var streamModel string
	if streamed {
		ct, _ := r.Context().Value(upstreamContentTypeKey{}).(string)
		res := captureStreamedResponse(ct, streamDialect(format), respBody, 0, fp)
		x, serverTools, streamModel = res.Extracts, len(res.ServerToolCalls), res.Model
	} else if resp, err := extract.ParseResponse(format, respBody, fp); err == nil {
		resp.Apply(&x)
		serverTools = len(resp.ServerToolCalls)
	}
	if req, err := extract.ParseRequestExtracts(format, reqBody, fp); err == nil {
		req.Apply(&x)
	}
	requested := requestedModel(r)
	rec.Update(func(ev *agenttrace.Event) {
		markModelCall(r.Context(), ev)
		ev.Provider = metrics.GenAIProviderName(string(llm.Vendor))
		ev.Operation = metrics.OperationChat
		ev.RequestModel = firstNonEmptyString(requested, llm.DefaultModel)
		ev.Resource = agenttrace.Resource{Type: agenttrace.ResourceLLM, ID: uintString(llm.ID), Name: llm.Name}
		fillAppIdentity(r.Context(), ev, app)
		ev.EndTime = time.Now()
		ev.HTTPStatus = status
		if status >= http.StatusBadRequest {
			ev.Status = agenttrace.StatusError
			if ev.ErrorType == "" {
				ev.ErrorType = strconv.Itoa(status)
			}
		}
		if record != nil {
			ev.ResponseModel = record.Name
			ev.Usage = usageFromRecord(record)
		}
		if streamModel != "" {
			// A stream's record names the requested model; the vendor's
			// events name the one that answered (jyx.165).
			ev.ResponseModel = streamModel
		}
		ev.Extracts = x
		if serverTools > 0 {
			if ev.Attributes == nil {
				ev.Attributes = map[string]string{}
			}
			ev.Attributes["tyk.server_tool_calls"] = strconv.Itoa(serverTools)
		}
	})
	applyDeclaredBody(r.Context(), rec, reqBody)
	rec.CaptureRaw(agenttrace.PartRequest, "application/json", reqBody)
	rec.CaptureRaw(agenttrace.PartResponse, "application/json", respBody)
}

// upstreamContentTypeKey carries a streamed upstream response's Content-Type
// to its capture, which needs it to frame a binary event stream (SSE and
// NDJSON are recognised from the body).
type upstreamContentTypeKey struct{}

// withUpstreamContentType notes resp's Content-Type on r while tracing is
// on; otherwise it returns r unchanged.
func withUpstreamContentType(r *http.Request, resp *http.Response) *http.Request {
	if agenttrace.From(r.Context()) == nil || resp == nil {
		return r
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), upstreamContentTypeKey{}, ct))
}

// captureOuterCall records the /ai/ bridge's logical LLM call on the outer
// hop: the LLM and model that answered, how many rungs were tried, the
// status, and the extracts from the OpenAI-shaped exchange. The usage and
// cost belong to the inner hop that answered (its chat record); the
// assembler folds the inner hops in as attempts of this call.
func (p *Proxy) captureOuterCall(r *http.Request, served llmAttempt, tried, status int, reqBody, respBody []byte) {
	p.captureOuterCallAs(r, requestFilterFormatOpenAI, served, tried, status, reqBody, respBody)
}

// captureOuterCallAs is captureOuterCall for a bridge whose client speaks
// format (the /anthropic/ bridge's Anthropic Messages).
func (p *Proxy) captureOuterCallAs(r *http.Request, format string, served llmAttempt, tried, status int, reqBody, respBody []byte) {
	rec := agenttrace.From(r.Context())
	if rec == nil {
		return
	}
	if served.conf == nil {
		rec.Update(func(ev *agenttrace.Event) {
			markModelCall(r.Context(), ev)
			ev.Attempt = uint32(tried)
			ev.HTTPStatus, ev.Status = status, agenttrace.StatusError
		})
		return
	}
	app, _ := r.Context().Value("app").(*models.App)
	p.goAnalyzeFor(r, func() {
		fp := agenttrace.CurrentFingerprinter()
		var x agenttrace.Extracts
		if resp, err := extract.ParseResponse(format, respBody, fp); err == nil {
			resp.Apply(&x)
		}
		if req, err := extract.ParseRequestExtracts(format, reqBody, fp); err == nil {
			req.Apply(&x)
		}
		rec.Update(func(ev *agenttrace.Event) {
			markModelCall(r.Context(), ev)
			ev.Provider = metrics.GenAIProviderName(string(served.conf.Vendor))
			ev.Operation = metrics.OperationChat
			ev.RequestModel, ev.ResponseModel = served.model, served.model
			ev.Resource = agenttrace.Resource{Type: agenttrace.ResourceLLM, ID: uintString(served.conf.ID), Name: served.conf.Name}
			fillAppIdentity(r.Context(), ev, app)
			ev.Attempt = uint32(tried)
			ev.HTTPStatus = status
			ev.EndTime = time.Now()
			ev.Extracts = x
		})
		applyDeclaredBody(r.Context(), rec, reqBody)
		rec.CaptureRaw(agenttrace.PartRequest, "application/json", reqBody)
		rec.CaptureRaw(agenttrace.PartResponse, "application/json", respBody)
	})
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// captureOuterFailure records an /ai/ or /anthropic/ bridge call that no rung
// answered (a filter or budget refused it, or every vendor failed): what was
// asked, of which LLM and model (the last rung tried), the request as the
// client sent it, and the status. Without it the refused turn has no user
// message and no model (midsommar-clean-b66). There is no response, usage
// or cost: nothing reached a vendor, or what did was refused.
func (p *Proxy) captureOuterFailure(r *http.Request, format string, attempted llmAttempt, tried, status int, reqBody []byte) {
	rec := agenttrace.From(r.Context())
	if rec == nil {
		return
	}
	if attempted.conf == nil {
		p.captureOuterCallAs(r, format, llmAttempt{}, tried, status, reqBody, nil)
		return
	}
	app, _ := r.Context().Value("app").(*models.App)
	p.goAnalyzeFor(r, func() {
		fp := agenttrace.CurrentFingerprinter()
		var x agenttrace.Extracts
		if req, err := extract.ParseRequestExtracts(format, reqBody, fp); err == nil {
			req.Apply(&x)
		}
		rec.Update(func(ev *agenttrace.Event) {
			markModelCall(r.Context(), ev)
			ev.Provider = metrics.GenAIProviderName(string(attempted.conf.Vendor))
			ev.Operation = metrics.OperationChat
			ev.RequestModel = attempted.model
			ev.Resource = agenttrace.Resource{Type: agenttrace.ResourceLLM, ID: uintString(attempted.conf.ID), Name: attempted.conf.Name}
			fillAppIdentity(r.Context(), ev, app)
			ev.Attempt = uint32(tried)
			ev.HTTPStatus, ev.Status = status, agenttrace.StatusError
			if ev.ErrorType == "" {
				ev.ErrorType = strconv.Itoa(status)
			}
			ev.EndTime = time.Now()
			ev.Extracts = x
		})
		applyDeclaredBody(r.Context(), rec, reqBody)
		rec.CaptureRaw(agenttrace.PartRequest, "application/json", reqBody)
	})
}
