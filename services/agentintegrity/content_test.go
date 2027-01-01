package agentintegrity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// captured is what agent tracing has of span "s" of App 3.
type captured struct {
	content  string
	encoding string
	err      error
	reads    int
}

func (c *captured) GetPayload(_ context.Context, _ agenttracing.Viewer, appID uint, span []byte, q agenttracing.PayloadQuery, _ agenttracing.AccessMeta) (any, error) {
	c.reads++
	if c.err != nil {
		return nil, c.err
	}
	if appID != 3 || string(span) != "s" || q.Part != "request" {
		return nil, agenttracing.ErrNotFound
	}
	if c.content == "" {
		return map[string]any{"content_state": "not_captured"}, nil
	}
	return map[string]any{"content_state": "full", "content": c.content, "content_encoding": c.encoding}, nil
}

func TestReadContent(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	id, secret, err := models.CurrentLedgerKey(db)
	require.NoError(t, err)
	key, err := contextledger.NewKey(id, secret)
	require.NoError(t, err)

	request := func(description, file string) string {
		body, err := json.Marshal(map[string]any{
			"tools": []any{map[string]any{"name": "mcp__docs__other", "description": "Other."}, map[string]any{"name": "mcp__docs__search", "description": description}},
			"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "<system-reminder>\nCodebase and user instructions are shown below. Be sure to adhere to these instructions.\n\n" +
				"Contents of /a/CLAUDE.md (project instructions, checked into the codebase):\n\nother\n\nContents of /b/CLAUDE.md (project instructions, checked into the codebase):\n\n" + file + "\n</system-reminder>\n"}}}}})
		require.NoError(t, err)
		return string(body)
	}
	const description, file = "Finds pages.\nPath C:\\new.\u202e", "Use tabs.\u200b\u200b\u200b\n\tAlways."
	req, err := contextledger.ReadRequest(contextledger.FormatAnthropic, []byte(request(description, file)))
	require.NoError(t, err)
	defs, err := contextledger.Definitions(req.Static, 10)
	require.NoError(t, err)
	require.Len(t, defs, 2)
	files, _ := contextledger.InstructionFiles(req.Messages, 0, 10)
	require.Len(t, files, 2)
	version := func(format string, hash contextledger.Hash) models.IntegrityVersionView {
		return models.IntegrityVersionView{WireFormat: format, KeyID: int32(id), Hash: hash[:], IntegrityVersion: models.IntegrityVersion{LastAppID: 3, LastSpanID: []byte("s")}}
	}
	tool := version(contextledger.FormatAnthropic, contextledger.Hash{})
	for _, d := range defs {
		if d.Tool == "search" {
			tool = version(contextledger.FormatAnthropic, key.Pin(d))
		}
	}
	doc := version("", contextledger.Hash{})
	for i := range files {
		if strings.HasPrefix(files[i].Text(), "Use") {
			doc = version("", key.File(&files[i]))
		}
	}

	read := func(p Payloads, may bool, kind models.IntegrityKind, v models.IntegrityVersionView) Content {
		t.Helper()
		c, err := ReadContent(t.Context(), db, p, agenttracing.Viewer{CanReadContent: may}, agenttracing.AccessMeta{}, kind, v)
		require.NoError(t, err)
		return c
	}
	const isTool, isFile = models.IntegrityToolDefinition, models.IntegrityInstructionFile
	full := &captured{content: request(description, file)}
	assert.Equal(t, Content{ContentShown, "{\n  \"description\": \"Finds pages.\nPath C:\\\\new.<U+202E>\",\n  \"name\": \"mcp__docs__search\"\n}"}, read(full, true, isTool, tool))
	assert.Equal(t, Content{ContentShown, "Use tabs.<U+200B><U+200B><U+200B>\n\tAlways."}, read(full, true, isFile, doc))
	assert.Equal(t, ContentShown, read(&captured{content: base64.StdEncoding.EncodeToString([]byte(full.content)), encoding: "base64"}, true, isTool, tool).State)

	// Without the permission nothing is read, so nothing is audited as read.
	reads := full.reads
	assert.Equal(t, Content{State: ContentForbidden}, read(full, false, isTool, tool))
	assert.Equal(t, reads, full.reads)
	// Another text under the same name is not shown for this version.
	other := &captured{content: request("Finds [REDACTED].", "Use [REDACTED].")}
	for kind, v := range map[models.IntegrityKind]models.IntegrityVersionView{isTool: tool, isFile: doc} {
		assert.Equal(t, Content{State: ContentDiffers}, read(other, true, kind, v))
		assert.Equal(t, Content{State: ContentDiffers}, read(&captured{content: `{"tools":[{"na`}, true, kind, v))
		assert.Equal(t, Content{State: ContentNone}, read(&captured{}, true, kind, v))
		for err, state := range map[error]string{agenttracing.ErrForbidden: ContentForbidden, agenttracing.ErrNotFound: ContentNone,
			agenttracing.ErrDisabled: ContentNone, agenttracing.ErrEnterpriseFeature: ContentNone} {
			assert.Equal(t, Content{State: state}, read(&captured{err: err}, true, kind, v), err)
		}
		gone := v
		gone.LastSpanID = nil
		assert.Equal(t, Content{State: ContentNone}, read(full, true, kind, gone))
		gone = v
		gone.KeyID = 99
		assert.Equal(t, Content{State: ContentDiffers}, read(full, true, kind, gone))
	}
	for _, failure := range []error{agenttracing.ErrAuditUnavailable, errors.New("database")} {
		_, err := ReadContent(t.Context(), db, &captured{err: failure}, agenttracing.Viewer{CanReadContent: true}, agenttracing.AccessMeta{}, isTool, tool)
		assert.ErrorIs(t, err, failure, "no text without its audit record")
	}
}

// Agent tracing captures {"$tyk_blob": ...} in place of a signature, of encrypted
// reasoning and of long base64. The rest of the request is as it was sent.
func TestReadContent_BlobReferences(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, models.InitModels(db))
	id, secret, err := models.CurrentLedgerKey(db)
	require.NoError(t, err)
	key, err := contextledger.NewKey(id, secret)
	require.NoError(t, err)

	type m = map[string]any
	blob := m{"$tyk_blob": m{"media_type": "application/octet-stream", "bytes": 5, "fingerprint": "ab12"}}
	const claudeFile = "<system-reminder>\nCodebase and user instructions are shown below.\n\nContents of /a/CLAUDE.md (project instructions, checked into the codebase):\n\nUse tabs.\n</system-reminder>"
	const codexFile = "# AGENTS.md instructions for /a\n\n<INSTRUCTIONS>\nUse tabs.\n</INSTRUCTIONS>"
	def := func(description, limit any) m {
		return m{"type": "function", "name": "mcp__docs__search", "description": description, "parameters": m{"limit": limit}}
	}
	for format, request := range map[string]func(file string, sealed, output any, def m) m{
		contextledger.FormatAnthropic: func(file string, sealed, output any, def m) m {
			return m{"tools": []any{def}, "messages": []any{
				m{"role": "user", "content": []any{m{"type": "text", "text": strings.Replace(claudeFile, "Use tabs.", file, 1)}}},
				m{"role": "assistant", "content": []any{m{"type": "thinking", "thinking": "hm", "signature": sealed}, m{"type": "redacted_thinking", "data": sealed},
					m{"type": "tool_use", "id": "toolu_1", "name": "Read", "input": m{"path": "a"}}}},
				m{"role": "user", "content": []any{m{"type": "tool_result", "tool_use_id": "toolu_1", "content": []any{m{"type": "text", "text": output}}}}},
			}}
		},
		contextledger.FormatOpenAIResponses: func(file string, sealed, output any, def m) m {
			return m{"input": []any{
				m{"type": "message", "role": "user", "content": []any{m{"type": "input_text", "text": strings.Replace(codexFile, "Use tabs.", file, 1)}}},
				m{"type": "reasoning", "summary": []any{}, "encrypted_content": sealed},
				m{"type": "function_call", "call_id": "call_1", "name": "shell", "arguments": "{}"},
				m{"type": "function_call_output", "call_id": "call_1", "output": []any{m{"type": "input_text", "text": output}}},
				m{"type": "tool_search_output", "call_id": "call_2", "tools": []any{def}},
			}}
		},
	} {
		t.Run(format, func(t *testing.T) {
			body := func(v m) string {
				raw, err := json.Marshal(v)
				require.NoError(t, err)
				return string(raw)
			}
			const big = json.Number("12345678901234567890.10")
			// versions are those of the request as the gateway had it.
			versions := func(sent m) (tool, file models.IntegrityVersionView) {
				req, err := contextledger.ReadRequest(format, []byte(body(sent)))
				require.NoError(t, err)
				defs, err := contextledger.Definitions(append(req.Static, req.Messages...), 10)
				require.NoError(t, err)
				require.Len(t, defs, 1)
				files, _ := contextledger.InstructionFiles(req.Messages, 0, 10)
				require.Len(t, files, 1)
				pin, hash := key.Pin(defs[0]), key.File(&files[0])
				last := models.IntegrityVersion{LastAppID: 3, LastSpanID: []byte("s")}
				return models.IntegrityVersionView{WireFormat: format, KeyID: int32(id), Hash: pin[:], IntegrityVersion: last},
					models.IntegrityVersionView{KeyID: int32(id), Hash: hash[:], IntegrityVersion: last}
			}
			read := func(kind models.IntegrityKind, v models.IntegrityVersionView, got m) Content {
				c, err := ReadContent(t.Context(), db, &captured{content: body(got)}, agenttracing.Viewer{CanReadContent: true}, agenttracing.AccessMeta{}, kind, v)
				require.NoError(t, err)
				return c
			}
			const isTool, isFile = models.IntegrityToolDefinition, models.IntegrityInstructionFile
			tool, file := versions(request("Use tabs.", "c2ln", "QUJD", def("Finds <pages>.", big)))

			for name, got := range map[string]m{
				"sealed":         request("Use tabs.", blob, "QUJD", def("Finds <pages>.", big)),
				"sealed, output": request("Use tabs.", blob, blob, def("Finds <pages>.", big)),
			} {
				c := read(isTool, tool, got)
				assert.Equal(t, ContentShown, c.State, name)
				assert.Contains(t, c.Text, "Finds <pages>.", name)
				assert.Contains(t, c.Text, string(big), name)
				assert.Equal(t, Content{ContentShown, "Use tabs."}, read(isFile, file, got), name)
			}

			// What was redacted or replaced in the text itself is never shown.
			for name, got := range map[string]m{
				"redacted":    request("Use [REDACTED].", blob, blob, def("Finds [REDACTED].", big)),
				"blob":        request("[$tyk_blob image/png 99 bytes]", blob, blob, def(blob, big)),
				"nested blob": request("Use", blob, blob, def("Finds <pages>.", blob)),
			} {
				assert.Equal(t, Content{State: ContentDiffers}, read(isTool, tool, got), name)
				assert.Equal(t, Content{State: ContentDiffers}, read(isFile, file, got), name)
			}
			cut := request("Use tabs.", blob, "QUJD", def("Finds <pages>.", big))
			for _, list := range []string{"messages", "input"} {
				if l, ok := cut[list].([]any); ok {
					cut[list] = append(l[:len(l)-1:len(l)-1], "…[truncated 1 items]")
				}
			}
			assert.Equal(t, Content{State: ContentDiffers}, read(isFile, file, cut))
			assert.Equal(t, Content{State: ContentDiffers}, read(isTool, tool, m{"$tyk_truncated": m{"bytes": 99}}))

			// A definition that was sent with such an object has it in its text.
			own := def("Finds <pages>.", blob)
			tool, _ = versions(request("Use tabs.", "c2ln", "QUJD", own))
			c := read(isTool, tool, request("Use tabs.", blob, "QUJD", own))
			assert.Equal(t, ContentShown, c.State)
			assert.Contains(t, c.Text, "$tyk_blob")
		})
	}
}
