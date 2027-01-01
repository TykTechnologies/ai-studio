package agentintegrity

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Why there is no text of a version.
const (
	ContentShown = "shown"
	// ContentForbidden: the reader may not see what calls had.
	ContentForbidden = "forbidden"
	// ContentNone: no captured payload is kept of a call that had it. Agent tracing
	// did not capture it, or its retention is over. It is never kept longer for this.
	ContentNone = "not_captured"
	// ContentDiffers: the captured request does not have it as the hash has it,
	// because the capture redacted or shortened it.
	ContentDiffers = "redacted_or_cut"
)

// Content is the text of a version, or why there is none.
type Content struct {
	State string `json:"state"`
	// Text has what a reader would not see written out, such as <U+202E>.
	Text string `json:"text,omitempty"`
}

// Payloads reads what agent tracing captured (agenttracing.Service). It checks the
// reader, and writes an audit record for each payload before it returns it.
type Payloads interface {
	GetPayload(ctx context.Context, v agenttracing.Viewer, appID uint, spanID []byte, q agenttracing.PayloadQuery, m agenttracing.AccessMeta) (any, error)
}

// ReadContent finds the text of a version in the captured request of the last call
// that had it. The version's hash tells which text of the request it is.
func ReadContent(ctx context.Context, db *gorm.DB, p Payloads, viewer agenttracing.Viewer, meta agenttracing.AccessMeta, kind models.IntegrityKind, v models.IntegrityVersionView) (Content, error) {
	if !viewer.CanReadContent {
		return Content{State: ContentForbidden}, nil
	}
	if len(v.LastSpanID) == 0 {
		return Content{State: ContentNone}, nil
	}
	c, err := readCaptured(ctx, p, viewer, meta, v.LastAppID, v.LastSpanID)
	if err != nil || c.state != "" {
		return Content{State: c.state}, err
	}
	keys, err := models.LedgerKeys(db.WithContext(ctx))
	if err != nil {
		return Content{}, err
	}
	if key := keys[v.KeyID]; key != nil {
		if text, ok := find(key, c.body, kind, v); ok {
			return Content{State: ContentShown, Text: written(text)}, nil
		}
	}
	return Content{State: ContentDiffers}, nil
}

// capturedRequest is the request of a call as agent tracing has it.
type capturedRequest struct {
	state string // why there is none, "" if there is one
	body  []byte
	cut   bool // it was shortened
}

func readCaptured(ctx context.Context, p Payloads, viewer agenttracing.Viewer, meta agenttracing.AccessMeta, appID uint, span []byte) (c capturedRequest, err error) {
	res, err := p.GetPayload(ctx, viewer, appID, span, agenttracing.PayloadQuery{Part: agenttrace.PartRequest}, meta)
	switch {
	case errors.Is(err, agenttracing.ErrForbidden):
		return capturedRequest{state: ContentForbidden}, nil
	case errors.Is(err, agenttracing.ErrNotFound), errors.Is(err, agenttracing.ErrDisabled), errors.Is(err, agenttracing.ErrEnterpriseFeature):
		return capturedRequest{state: ContentNone}, nil
	case err != nil:
		return c, err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return c, err
	}
	var payload struct {
		Content   *string `json:"content"`
		Encoding  string  `json:"content_encoding"`
		Truncated bool    `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return c, err
	}
	if payload.Content == nil {
		return capturedRequest{state: ContentNone}, nil
	}
	body := []byte(*payload.Content)
	if payload.Encoding == "base64" {
		if body, err = base64.StdEncoding.DecodeString(*payload.Content); err != nil {
			return c, fmt.Errorf("decode a captured request: %w", err)
		}
	}
	return capturedRequest{body: body, cut: payload.Truncated}, nil
}

// formats are the wire formats a request of an instruction file can have: its
// version does not say.
var formats = []string{contextledger.FormatAnthropic, contextledger.FormatOpenAIResponses, contextledger.FormatOpenAI, contextledger.FormatGoogleAI}

const blobKey = "$tyk_blob"

// withoutBlobs is a captured request as contextledger.ReadRequest takes it. Agent
// tracing has an object in place of a string it does not keep, such as a thinking
// block's signature or encrypted reasoning, which no vendor documents there. A
// string takes its place, so that the rest of the request can be read.
//
// The definitions of tools stay as captured: one can have such an object itself. And
// what find returns has the hash of what was sent, which a text that lost something
// to a blob has not.
func withoutBlobs(body []byte) []byte {
	if !bytes.Contains(body, []byte(blobKey)) || !json.Valid(body) {
		return body
	}
	var request any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // a hash covers numbers as they are written
	if dec.Decode(&request) != nil {
		return body
	}
	var replace func(v any) any
	replace = func(v any) any {
		switch v := v.(type) {
		case []any:
			for i := range v {
				v[i] = replace(v[i])
			}
		case map[string]any:
			if _, ok := v[blobKey].(map[string]any); ok && len(v) == 1 {
				return blobKey
			}
			for name := range v {
				if name != "tools" {
					v[name] = replace(v[name])
				}
			}
		}
		return v
	}
	out, err := json.Marshal(replace(request))
	if err != nil {
		return body
	}
	return out
}

func find(key *contextledger.Key, body []byte, kind models.IntegrityKind, v models.IntegrityVersionView) (text string, ok bool) {
	body = withoutBlobs(body)
	try := formats
	if v.WireFormat != "" {
		try = []string{v.WireFormat}
	}
	for _, format := range try {
		req, err := contextledger.ReadRequest(format, body)
		if err != nil {
			continue
		}
		if kind == models.IntegrityInstructionFile {
			files, _ := contextledger.InstructionFiles(req.Messages, 0, contextledger.MaxFiles)
			for i := range files {
				if h := key.File(&files[i]); bytes.Equal(h[:], v.Hash) {
					return files[i].Text(), true
				}
			}
			continue
		}
		defs, err := contextledger.Definitions(slices.Concat(req.Static, req.Messages), contextledger.MaxBlocks)
		if err != nil {
			continue
		}
		for _, d := range defs {
			if h := key.Pin(d); bytes.Equal(h[:], v.Hash) {
				return indented(d.Text()), true
			}
		}
	}
	return "", false
}

// indented is JSON as a reader likes it: indented, with the line breaks in its
// strings as such, so that a diff shows which line of a description changed.
func indented(text string) string {
	var out bytes.Buffer
	if json.Indent(&out, []byte(text), "", "  ") != nil {
		return text
	}
	var b strings.Builder
	escaped := false
	for _, r := range out.String() {
		switch {
		case escaped && r == 'n':
			b.WriteRune('\n')
		case escaped:
			b.WriteRune('\\')
			b.WriteRune(r)
		case r != '\\':
			b.WriteRune(r)
		}
		escaped = r == '\\' && !escaped
	}
	return b.String()
}

// written writes out what a reader would not see.
func written(text string) string {
	hidden := func(r rune) bool {
		return r != '\n' && r != '\t' && (unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) || templates.Invisible(r))
	}
	if !strings.ContainsFunc(text, hidden) {
		return text
	}
	var b strings.Builder
	for _, r := range text {
		if hidden(r) {
			fmt.Fprintf(&b, "<U+%04X>", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
