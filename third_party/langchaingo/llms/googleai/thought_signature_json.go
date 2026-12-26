package googleai

// Tyk: this file is not in upstream langchaingo. It moved here from
// proxy/gemini_thought_signatures.go so that the proxy's /ai and /v1 bridges
// and the Studio Chat clients (SignatureTransport, and the Vertex gRPC
// interceptors in ../vertex) carry Gemini 3 thought signatures the same way.
//
// A Gemini 3 model returns a thoughtSignature on its functionCall parts and
// refuses the next turn (400) when those parts come back without it. Neither
// Google client the drivers use has a field for it, so it is carried past the
// client: on the response each functionCall part's thoughtSignature moves into
// the call's args under ThoughtSignatureArg, where convertCandidates moves it
// into the tool call's ID (thought_signature.go); on the next request
// convertParts puts it back in the args and RestoreThoughtSignaturesJSON
// restores it on the part. When a turn's first call has no signature to
// restore, it is sent with Google's placeholder instead, so the request is
// never refused for it. The reserved args key never reaches the caller or the
// API.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"google.golang.org/api/option"
	"google.golang.org/api/option/internaloption"
	htransport "google.golang.org/api/transport/http"
)

const thoughtSignatureField = "thoughtSignature"

var (
	thoughtSignatureFieldBytes = []byte(`"` + thoughtSignatureField + `"`)
	functionCallBytes          = []byte(`"functionCall"`)
)

// PlaceholderThoughtSignature is Google's documented stand-in for a signature
// that cannot be recovered: it lets the request through, without the
// reasoning context the real one carries.
const PlaceholderThoughtSignature = "skip_thought_signature_validator"

// RestoreThoughtSignaturesJSON puts the thought signatures back on a Gemini
// generateContent request body's role:model functionCall parts: a call's
// args[ThoughtSignatureArg] (decoded from its tool call ID) moves onto its
// part. Gemini signs the first call of each model turn, so when that one has
// no signature to restore (a client rewrote the ID, the history predates
// this, the ID was malformed) it gets the placeholder (not on Gemini 1.x and
// 2.x, see PlaceholderAllowed); other calls are left as they are. A body
// without function calls is returned as it is.
func RestoreThoughtSignaturesJSON(body []byte) []byte {
	if !bytes.Contains(body, functionCallBytes) {
		return body
	}
	var req map[string]any
	if err := decodeJSONNumbers(body, &req); err != nil {
		return body
	}
	changed := false
	model, _ := req["model"].(string)
	placeholder := PlaceholderAllowed(model)
	contents, _ := req["contents"].([]any)
	for _, c := range contents {
		content, _ := c.(map[string]any)
		parts, _ := content["parts"].([]any)
		isModel := content["role"] == "model"
		first := true
		for _, p := range parts {
			part, _ := p.(map[string]any)
			fc, ok := part["functionCall"].(map[string]any)
			if !ok {
				continue
			}
			args, _ := fc["args"].(map[string]any)
			sig, hasSig := args[ThoughtSignatureArg].(string)
			hasSig = hasSig && len(sig) <= MaxThoughtSignatureBytes
			if _, present := args[ThoughtSignatureArg]; present {
				delete(args, ThoughtSignatureArg) // never sent on, whatever the role
				changed = true
			}
			if !isModel {
				continue
			}
			switch {
			case hasSig && sig != "":
				part[thoughtSignatureField] = sig
				changed = true
			case first && placeholder && part[thoughtSignatureField] == nil:
				part[thoughtSignatureField] = PlaceholderThoughtSignature
				changed = true
			}
			first = false
		}
	}
	if !changed {
		return body
	}
	out, err := json.Marshal(req)
	if err != nil {
		return body
	}
	return out
}

// CarryThoughtSignaturesJSON moves each functionCall part's thoughtSignature into
// the call's args under ThoughtSignatureArg, in one generateContent response
// object. An object without a signature is returned as it is.
func CarryThoughtSignaturesJSON(chunk []byte) []byte {
	if !bytes.Contains(chunk, thoughtSignatureFieldBytes) {
		return chunk
	}
	var resp map[string]any
	if err := decodeJSONNumbers(chunk, &resp); err != nil {
		return chunk
	}
	changed := false
	candidates, _ := resp["candidates"].([]any)
	for _, c := range candidates {
		candidate, _ := c.(map[string]any)
		content, _ := candidate["content"].(map[string]any)
		parts, _ := content["parts"].([]any)
		for _, p := range parts {
			part, _ := p.(map[string]any)
			fc, ok := part["functionCall"].(map[string]any)
			sig, hasSig := part[thoughtSignatureField].(string)
			if !ok || !hasSig || sig == "" {
				continue
			}
			args, _ := fc["args"].(map[string]any)
			if args == nil {
				args = map[string]any{}
				fc["args"] = args
			}
			args[ThoughtSignatureArg] = sig
			delete(part, thoughtSignatureField)
			changed = true
		}
	}
	if !changed {
		return chunk
	}
	out, err := json.Marshal(resp)
	if err != nil {
		return chunk
	}
	return out
}

// PlaceholderAllowed reports whether a model gets the placeholder for a
// signature it cannot have back. Gemini 1.x and 2.x models do not require
// signatures and their acceptance of the placeholder is unverified, so they
// get none; real signatures are restored for every model.
func PlaceholderAllowed(model string) bool {
	// Tyk: the model is the last segment of a resource name: models/{m}
	// (Gemini API) or projects/{p}/locations/{l}/publishers/google/models/{m}
	// (Vertex).
	if i := strings.LastIndex(model, "models/"); i >= 0 {
		model = model[i+len("models/"):]
	}
	return !strings.HasPrefix(model, "gemini-1") && !strings.HasPrefix(model, "gemini-2")
}

func decodeJSONNumbers(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(v)
}

// signatureCarrier is a response body that applies carryThoughtSignatures to
// every top-level JSON object of the stream as it completes: the elements of a
// streamed JSON array ([{...},{...}]) or a single object. Everything between
// the objects passes through as it is, and an object is passed on as soon as
// its closing brace arrives, so a stream is not held back.
type signatureCarrier struct {
	src  *bufio.Reader
	body io.Closer
	out  bytes.Buffer // bytes ready for the reader
	obj  bytes.Buffer // the top-level object being read
	// depth counts open brackets and braces; objDepth is the depth at which
	// the current top-level object started (-1: none).
	depth, objDepth int
	inString, esc   bool
	// observe, when set, sees each complete top-level object before the
	// signatures are carried (not one passed through for its size).
	observe func(obj []byte)
	// reasons is the SDK's finish reason enum (nameUnknownFinishReasons).
	reasons map[string]int32
	// safetyStops: see NewSignatureCarrier.
	safetyStops map[string]bool
	// passthrough is set when the current object outgrew MaxCarriedObject:
	// the rest of it is passed on as it is, unbuffered.
	passthrough bool
	err         error
}

// MaxCarriedObject bounds one buffered response object. A Gemini chunk is far
// smaller; a larger one is passed on unchanged rather than held in memory.
const MaxCarriedObject = 16 << 20

// NewSignatureCarrier wraps a Gemini generateContent response body (one
// JSON object, a streamed JSON array or Server-Sent Events) in a
// signatureCarrier, for the Google AI client. It also makes finish reasons
// that client has no name for readable (nameUnknownFinishReasons). observe may
// be nil.
//
// safetyStops, when set, are the finish reasons, by name or number, with which
// the vendor stops an answer for safety. The client then returns such an
// answer, with StopReason "FinishReasonSafety", instead of an error or another
// reason.
func NewSignatureCarrier(body io.ReadCloser, observe func(obj []byte), safetyStops map[string]bool) io.ReadCloser {
	return &signatureCarrier{src: bufio.NewReader(body), body: body, objDepth: -1, observe: observe, safetyStops: safetyStops}
}

func (s *signatureCarrier) Read(p []byte) (int, error) {
	for s.out.Len() == 0 && s.err == nil {
		s.fill()
	}
	if s.out.Len() > 0 {
		return s.out.Read(p)
	}
	return 0, s.err
}

// fill consumes what the source has buffered (at least one byte).
func (s *signatureCarrier) fill() {
	b, err := s.src.ReadByte()
	if err != nil {
		if s.obj.Len() > 0 { // a truncated object: pass on what came
			s.out.Write(s.obj.Bytes())
			s.obj.Reset()
		}
		s.err = err
		return
	}
	s.step(b)
	for n := s.src.Buffered(); n > 0; n-- {
		b, _ = s.src.ReadByte()
		s.step(b)
	}
}

func (s *signatureCarrier) step(b byte) {
	if s.objDepth < 0 {
		// Outside any top-level object: an array's brackets and separators.
		switch {
		case b == '{' && s.depth <= 1:
			s.objDepth = s.depth
			s.depth++
			s.obj.WriteByte(b)
			return
		case b == '[':
			s.depth++
		case b == ']' && s.depth > 0:
			s.depth--
		}
		s.out.WriteByte(b)
		return
	}
	if s.passthrough {
		s.out.WriteByte(b)
	} else {
		s.obj.WriteByte(b)
		if s.obj.Len() > MaxCarriedObject {
			s.out.Write(s.obj.Bytes())
			s.obj.Reset()
			s.passthrough = true
		}
	}
	switch {
	case s.esc:
		s.esc = false
	case s.inString:
		if b == '\\' {
			s.esc = true
		} else if b == '"' {
			s.inString = false
		}
	case b == '"':
		s.inString = true
	case b == '{' || b == '[':
		s.depth++
	case b == '}' || b == ']':
		s.depth--
		if s.depth == s.objDepth {
			if !s.passthrough {
				if s.observe != nil {
					s.observe(s.obj.Bytes())
				}
				s.out.Write(nameUnknownFinishReasons(CarryThoughtSignaturesJSON(s.obj.Bytes()), s.reasons, s.safetyStops))
			}
			s.obj.Reset()
			s.objDepth = -1
			s.passthrough = false
		}
	}
}

func (s *signatureCarrier) Close() error { return s.body.Close() }

// SignatureTransport is an http.RoundTripper for the Gemini REST API (Google
// AI, and Vertex over REST) that carries thought signatures past a Google
// client: it restores them on a request body (RestoreThoughtSignaturesJSON)
// and carries them on a successful response (NewSignatureCarrier). base nil
// is http.DefaultTransport.
//
// reasons is the finish reason enum of that client's SDK, nil for the Google
// AI one.
func SignatureTransport(base http.RoundTripper, reasons map[string]int32) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return signatureTransport{base, reasons}
}

type signatureTransport struct {
	base    http.RoundTripper
	reasons map[string]int32
}

func (t signatureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil && req.Body != http.NoBody {
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = RestoreThoughtSignaturesJSON(body)
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		req.ContentLength = int64(len(body))
		req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	resp, err := t.base.RoundTrip(req)
	if err == nil && resp.StatusCode < http.StatusMultipleChoices && resp.Body != nil {
		resp.Body = &signatureCarrier{src: bufio.NewReader(resp.Body), body: resp.Body, objDepth: -1, reasons: t.reasons}
		// The carried body's length differs from the upstream's.
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
	}
	return resp, err
}

// cloudPlatformScope is the OAuth scope for a client that looks its
// credentials up itself, as the Google clients default to.
const cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"

// WithThoughtSignatures makes the client carry Gemini 3 thought signatures
// itself, for a caller that does not go through the proxy's loopback
// transport (Studio Chat): a REST client gets an HTTP client with
// SignatureTransport (SignatureHTTPClientOption), and the Vertex gRPC client
// gets interceptors. Not for a client given its own HTTP client.
func WithThoughtSignatures() Option {
	return func(opts *Options) {
		opts.ThoughtSignatures = true
	}
}

// SignatureHTTPClientOption returns an option.WithHTTPClient whose client
// authenticates as opts say (API key, token source, credentials, or the
// host's credentials when opts have none) and carries thought signatures
// (SignatureTransport, see there for reasons), for a REST client built
// from opts.
func SignatureHTTPClientOption(ctx context.Context, opts []option.ClientOption, reasons map[string]int32) (option.ClientOption, error) {
	return restHTTPClientOption(ctx, SignatureTransport(nil, reasons), opts)
}

// Tyk: restHTTPClientOption returns an option.WithHTTPClient whose client
// authenticates as opts say and sends through base. An API key goes in the
// x-goog-api-key header, never the URL (keyInHeader), and the caller's
// request URL is never written to (ownURL), so transport errors, which
// quote it, never carry the key (C-H3).
func restHTTPClientOption(ctx context.Context, base http.RoundTripper, opts []option.ClientOption) (option.ClientOption, error) {
	opts = append([]option.ClientOption{internaloption.WithDefaultScopes(cloudPlatformScope)}, opts...)
	t, err := htransport.NewTransport(ctx, keyInHeader{base}, opts...)
	if err != nil {
		return nil, err
	}
	return option.WithHTTPClient(&http.Client{Transport: ownURL{t}}), nil
}

// Tyk: ownURL hands the transports below it a clone of the request. The
// API key transport option.WithAPIKey installs copies the request shallowly
// and sets key= on the URL it shares with the caller's request, the URL
// http.Client quotes in its errors.
type ownURL struct{ base http.RoundTripper }

func (t ownURL) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req.Clone(req.Context()))
}

// Tyk: keyInHeader moves an API key from the URL (key=, where
// option.WithAPIKey puts it) to the x-goog-api-key header Google AI also
// accepts, so it is not in the URL logs and errors show.
type keyInHeader struct{ base http.RoundTripper }

func (t keyInHeader) RoundTrip(req *http.Request) (*http.Response, error) {
	q := req.URL.Query()
	key := q.Get("key")
	if key == "" {
		return t.base.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	q.Del("key")
	r.URL.RawQuery = q.Encode()
	r.Header.Set("x-goog-api-key", key)
	return t.base.RoundTrip(r)
}
