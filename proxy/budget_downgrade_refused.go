package proxy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A client writes its requests for the model that it asks for. A cheaper model
// can refuse one as invalid: it lacks a parameter, or the conversation is too long
// for it. The client then gets the refusal of the used-up budget, because the
// vendor's error says nothing about a budget or another model. Requests are not
// rewritten.

// maxVendorError is how much of a vendor's error is read.
const maxVendorError = 1 << 20

// vendorRefusal is a vendor's refusal of a request that was switched to a
// cheaper model.
type vendorRefusal struct {
	status     int
	kind, code string // readVendorError
}

// refuseSwitched replaces resp, a vendor's answer to r, by the refusal of the
// budget that switched r to a cheaper model, if the vendor says that the request
// is not valid. Call it before anything is sent to w.
func (p *Proxy) refuseSwitched(w http.ResponseWriter, r *http.Request, llm *models.LLM, app *models.App, resp *http.Response) {
	d := downgradedFrom(r.Context())
	if d == nil || d.from == d.model || len(d.refusals) == 0 ||
		!slices.Contains([]int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity}, resp.StatusCode) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxVendorError))
	rest := io.Reader(resp.Body)
	if err != nil {
		rest = errorReader{err}
	}
	closer := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), rest), closer}

	plain := &http.Response{Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(raw))}
	decodeStream(plain)
	body, _ := io.ReadAll(io.LimitReader(plain.Body, maxVendorError))
	kind, code, invalid := readVendorError(resp.Header, body)
	if !invalid {
		return
	}
	of := vendorRefusal{status: resp.StatusCode, kind: kind, code: code}
	log.Warn().Ctx(r.Context()).Str("from_model", cutModelName(d.from)).Str("to_model", d.model).
		Int("vendor_status", of.status).Str("vendor_error_type", of.kind).Str("vendor_error_code", of.code).
		Msg("the cheaper model of a used-up budget refused a request")
	p.logOnlyBudgets.noteRefused(r, app, llm, d, of)
	recordPolicyBlock(r.Context(), "budget", "budget")

	clearServedHeaders(w)
	answer := &heldResponse{header: http.Header{}}
	respondBudgetDenial(answer, r, llm.Vendor, http.StatusForbidden, "Budget limit exceeded", d.cannotContinue())
	_ = closer.Close()
	resp.StatusCode, resp.Status = answer.status, ""
	resp.Header = answer.header
	resp.Trailer = nil
	resp.Body = io.NopCloser(&answer.body)
	resp.ContentLength = int64(answer.body.Len())
}

// cannotContinue is the refusal of a request that the cheaper model does not
// take: that of the budget that is free again last.
func (d *downgraded) cannotContinue() error {
	last := d.refusals[0]
	for _, r := range d.refusals[1:] {
		if !last.ResetsAt.IsZero() && (r.ResetsAt.IsZero() || r.ResetsAt.After(last.ResetsAt)) {
			last = r
		}
	}
	of := *last
	of.Err = fmt.Errorf("%w. Requests go on with the cheaper model %s, which cannot continue this one", last.Err, d.model)
	return &of
}

// heldResponse keeps an answer.
type heldResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (h *heldResponse) Header() http.Header         { return h.header }
func (h *heldResponse) WriteHeader(status int)      { h.status = status }
func (h *heldResponse) Write(b []byte) (int, error) { return h.body.Write(b) }

// aboutAccount are the words of an error that is about the key or the account,
// though its status says that the request is invalid.
var aboutAccount = regexp.MustCompile(`(?i)api[_ ]key|credit balance|billing|failed_precondition|authentication_error|permission`)

// plainCode is what a vendor's error type or code looks like.
var plainCode = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// maxVendorCode is how much of one is kept.
const maxVendorCode = 64

// vendorCode is an error type or code as it may be stored, "" when it is not one:
// it comes from outside, like the message.
func vendorCode(s string) string {
	if !plainCode.MatchString(s) {
		return ""
	}
	return s[:min(len(s), maxVendorCode)]
}

// readVendorError reads the type and code of a vendor's error, never its message,
// which can have the caller's text. invalid is false for an error about the key or
// the account.
func readVendorError(header http.Header, body []byte) (kind, code string, invalid bool) {
	var answer struct {
		Message string          `json:"message"` // Bedrock
		Error   json.RawMessage `json:"error"`
	}
	var in struct {
		Message string          `json:"message"`
		Type    string          `json:"type"`
		Status  string          `json:"status"`
		Code    json.RawMessage `json:"code"`
		Details json.RawMessage `json:"details"`
	}
	list := []json.RawMessage{}
	if json.Unmarshal(body, &list) == nil && len(list) > 0 { // Google's streams
		body = list[0]
	}
	_ = json.Unmarshal(body, &answer)
	if json.Unmarshal(answer.Error, &in) != nil {
		_ = json.Unmarshal(answer.Error, &in.Message) // a text
	}
	about := fmt.Sprint(in.Type, " ", in.Status, " ", string(in.Code), " ", string(in.Details), " ", in.Message, " ", answer.Message)
	// Bedrock names the type in a header, before a ":" and an address.
	aws, _, _ := strings.Cut(header.Get("X-Amzn-Errortype"), ":")
	code = string(in.Code) // a number
	if text := ""; json.Unmarshal(in.Code, &text) == nil {
		code = text
	}
	return vendorCode(cmp.Or(in.Type, in.Status, aws)), vendorCode(code), !aboutAccount.MatchString(about)
}
