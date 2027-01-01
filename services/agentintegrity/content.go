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
	res, err := p.GetPayload(ctx, viewer, v.LastAppID, v.LastSpanID, agenttracing.PayloadQuery{Part: agenttrace.PartRequest}, meta)
	switch {
	case errors.Is(err, agenttracing.ErrForbidden):
		return Content{State: ContentForbidden}, nil
	case errors.Is(err, agenttracing.ErrNotFound), errors.Is(err, agenttracing.ErrDisabled), errors.Is(err, agenttracing.ErrEnterpriseFeature):
		return Content{State: ContentNone}, nil
	case err != nil:
		return Content{}, err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return Content{}, err
	}
	var payload struct {
		Content  *string `json:"content"`
		Encoding string  `json:"content_encoding"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return Content{}, err
	}
	if payload.Content == nil {
		return Content{State: ContentNone}, nil
	}
	body := []byte(*payload.Content)
	if payload.Encoding == "base64" {
		if body, err = base64.StdEncoding.DecodeString(*payload.Content); err != nil {
			return Content{}, fmt.Errorf("decode a captured request: %w", err)
		}
	}
	keys, err := models.LedgerKeys(db.WithContext(ctx))
	if err != nil {
		return Content{}, err
	}
	if key := keys[v.KeyID]; key != nil {
		if text, ok := find(key, body, kind, v); ok {
			return Content{State: ContentShown, Text: written(text)}, nil
		}
	}
	return Content{State: ContentDiffers}, nil
}

// formats are the wire formats a request of an instruction file can have: its
// version does not say.
var formats = []string{contextledger.FormatAnthropic, contextledger.FormatOpenAIResponses, contextledger.FormatOpenAI, contextledger.FormatGoogleAI}

func find(key *contextledger.Key, body []byte, kind models.IntegrityKind, v models.IntegrityVersionView) (text string, ok bool) {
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
