package llmclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/switches"
)

// maxDecisionBytes bounds the answer read from a decision model.
const maxDecisionBytes = 1 << 20

// Decision is a decision model's answer.
type Decision struct {
	// Response is nil when the answer can't be read as one.
	Response *decisions.Response
	// Usage has the tokens and the model that answered.
	Usage *responses.DecisionResponse
}

// Decide asks a decision model, straight at the vendor, for an LLM the caller has
// already looked up. Its secret references are resolved here. The errors hold
// neither the endpoint's URL nor anything of the vendor's answer, which may
// repeat the input.
func Decide(ctx context.Context, llm *models.LLM, req *decisions.Request) (*Decision, error) {
	if llm == nil {
		return nil, errors.New("no LLM configured")
	}
	cp := *llm
	cp.APIKey = secrets.GetValue(cp.APIKey, false)
	cp.APIEndpoint = secrets.GetValue(cp.APIEndpoint, false)

	path := switches.DecisionEndpoint(cp.Vendor)
	format, ok := decisions.FormatForPath(path)
	if !ok {
		return nil, errors.New("this LLM's vendor does not serve decision models")
	}
	var body any = req
	if format == decisions.FormatSystemOne {
		so, err := decisions.ToSystemOne(req)
		if err != nil {
			return nil, err
		}
		body = so
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := switches.UpstreamEndpoint(&cp)
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("the LLM's API endpoint is not a URL")
	}
	exempt := netguard.ExemptionFor(cp.AllowInternalHost, endpoint)
	if err := exempt.ValidateURL(u); err != nil {
		return nil, err
	}
	u.Path, u.RawPath = requestformat.JoinUpstreamPath(u.Path, path), ""
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if err := switches.SetVendorAuthHeader(httpReq, &cp); err != nil {
		return nil, err
	}
	// Not an http.Client: its errors name the URL, and the input goes to the LLM's
	// endpoint and nowhere else, so no redirect is followed. ctx ends the call.
	resp, err := exempt.HTTPTransport().RoundTrip(httpReq)
	if err != nil {
		return nil, fmt.Errorf("the decision model was not reached: %w", transportCause(err))
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxDecisionBytes))
	if err != nil {
		return nil, fmt.Errorf("the decision model's answer was cut off: %w", transportCause(err))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the decision model answered with status %d", resp.StatusCode)
	}
	out := &Decision{}
	if out.Usage, err = responses.NewDecisionResponse(answer); err != nil {
		return nil, errors.New("the decision model's answer is not JSON")
	}
	if parsed, err := decisions.ParseResponse(answer, req); err == nil {
		out.Response = parsed
	}
	return out, nil
}

// transportCause is why a call failed, when that is ours or the connection's.
// Other errors can quote what the server sent.
func transportCause(err error) error {
	var connection *net.OpError
	var certificate *tls.CertificateVerificationError
	_, refused := netguard.Refusal(err)
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case refused:
		return err
	case errors.As(err, &connection):
		return connection
	case errors.As(err, &certificate):
		return certificate
	}
	return errors.New("the connection ended or what came is not HTTP")
}
