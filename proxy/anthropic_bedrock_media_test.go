package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-43: image and document blocks on the Anthropic Messages bridge.

var (
	mediaPayload = []byte("\x89PNG\r\n\x1a\n-pretend-image-bytes-")
	mediaB64     = base64.StdEncoding.EncodeToString(mediaPayload)
)

func mediaRequest(t *testing.T, content string) *AnthropicMessagesRequest {
	t.Helper()
	return &AnthropicMessagesRequest{
		MaxTokens: 64,
		Messages:  []AnthropicMessage{{Role: "user", Content: json.RawMessage(content)}},
	}
}

func imageJSON(mediaType, data string) string {
	return `{"type":"image","source":{"type":"base64","media_type":"` + mediaType + `","data":"` + data + `"}}`
}

func converseFor(t *testing.T, req *AnthropicMessagesRequest) []types.ContentBlock {
	t.Helper()
	input, err := (&Proxy{}).buildConverseInputFromAnthropic(oneHourModel, req)
	require.NoError(t, err)
	require.Len(t, input.Messages, 1)
	return input.Messages[0].Content
}

func TestAnthropicBridge_ImageFormats(t *testing.T) {
	for mediaType, want := range map[string]types.ImageFormat{
		"image/png": types.ImageFormatPng, "image/jpeg": types.ImageFormatJpeg,
		"image/gif": types.ImageFormatGif, "image/webp": types.ImageFormatWebp,
	} {
		t.Run(mediaType, func(t *testing.T) {
			content := converseFor(t, mediaRequest(t, `[{"type":"text","text":"what is this?"},`+imageJSON(mediaType, mediaB64)+`]`))
			require.Len(t, content, 2)
			img, ok := content[1].(*types.ContentBlockMemberImage)
			require.True(t, ok, "got %T", content[1])
			assert.Equal(t, want, img.Value.Format)
			src, ok := img.Value.Source.(*types.ImageSourceMemberBytes)
			require.True(t, ok)
			assert.Equal(t, mediaPayload, src.Value)
		})
	}
}

func TestAnthropicBridge_ToolResultImage(t *testing.T) {
	content := converseFor(t, mediaRequest(t, `[{"type":"tool_result","tool_use_id":"tu1","content":[`+
		`{"type":"text","text":"screenshot:"},`+imageJSON("image/png", mediaB64)+`]}]`))
	require.Len(t, content, 1)
	tr := content[0].(*types.ContentBlockMemberToolResult).Value
	require.Len(t, tr.Content, 2)
	assert.Equal(t, "screenshot:", tr.Content[0].(*types.ToolResultContentBlockMemberText).Value)
	img, ok := tr.Content[1].(*types.ToolResultContentBlockMemberImage)
	require.True(t, ok, "an image in a tool_result must not become text, got %T", tr.Content[1])
	assert.Equal(t, types.ImageFormatPng, img.Value.Format)
	assert.Equal(t, mediaPayload, img.Value.Source.(*types.ImageSourceMemberBytes).Value)
}

func TestAnthropicBridge_Documents(t *testing.T) {
	pdf := base64.StdEncoding.EncodeToString([]byte("%PDF-1.7 pretend"))
	content := converseFor(t, mediaRequest(t, `[`+
		`{"type":"document","title":"Q3 report: final!.pdf","source":{"type":"base64","media_type":"application/pdf","data":"`+pdf+`"}},`+
		`{"type":"document","source":{"type":"text","media_type":"text/plain","data":"plain notes"}},`+
		`{"type":"document","title":"Q3 report final.pdf","source":{"type":"text","media_type":"text/plain","data":"same name"}},`+
		`{"type":"tool_result","tool_use_id":"tu1","content":[{"type":"document","title":"  in   a\ttool  ","source":{"type":"base64","media_type":"text/csv","data":"YSxi"}}]}`+
		`]`))
	require.Len(t, content, 4)

	doc := func(b types.DocumentBlock) (types.DocumentFormat, string, []byte) {
		return b.Format, aws.ToString(b.Name), b.Source.(*types.DocumentSourceMemberBytes).Value
	}

	f, name, data := doc(content[0].(*types.ContentBlockMemberDocument).Value)
	assert.Equal(t, types.DocumentFormatPdf, f)
	assert.Equal(t, "Q3 report finalpdf", name, "only the characters Bedrock allows are kept")
	assert.Equal(t, []byte("%PDF-1.7 pretend"), data)

	f, name, data = doc(content[1].(*types.ContentBlockMemberDocument).Value)
	assert.Equal(t, types.DocumentFormatTxt, f)
	assert.Equal(t, "document-2", name, "no title falls back to document-N")
	assert.Equal(t, []byte("plain notes"), data)

	_, name, _ = doc(content[2].(*types.ContentBlockMemberDocument).Value)
	assert.Equal(t, "Q3 report finalpdf (2)", name, "names are unique per request")

	tr := content[3].(*types.ContentBlockMemberToolResult).Value
	require.Len(t, tr.Content, 1)
	td, ok := tr.Content[0].(*types.ToolResultContentBlockMemberDocument)
	require.True(t, ok, "got %T", tr.Content[0])
	f, name, data = doc(td.Value)
	assert.Equal(t, types.DocumentFormatCsv, f)
	assert.Equal(t, "in a tool", name, "whitespace runs collapse to one space")
	assert.Equal(t, []byte("a,b"), data)
}

func TestSanitizeDocumentName(t *testing.T) {
	assert.Equal(t, "a-b (c) [d]1", sanitizeDocumentName(" a-b  (c)\n[d]_1 "))
	assert.Equal(t, "", sanitizeDocumentName("日本語.;!"))
}

// The message names what was wrong, and the bridge answers 400
// invalid_request_error before calling Bedrock.
func TestAnthropicBridge_MediaRefusals(t *testing.T) {
	cases := []struct{ name, content, want string }{
		{"unsupported image type", `[` + imageJSON("image/bmp", mediaB64) + `]`, `image media type "image/bmp" is not supported`},
		{"malformed image base64", `[` + imageJSON("image/png", "not*base64") + `]`, "image source data is not valid base64"},
		{"url image", `[{"type":"image","source":{"type":"url","url":"http://169.254.169.254/latest"}}]`, "url image sources are not supported on Bedrock routes"},
		{"url document", `[{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}]`, "url document sources are not supported on Bedrock routes"},
		{"file image", `[{"type":"image","source":{"type":"file","file_id":"f1"}}]`, `image source type "file" is not supported`},
		{"image without source", `[{"type":"image"}]`, "image block has no source"},
		{"unsupported document type", `[{"type":"document","source":{"type":"base64","media_type":"application/zip","data":"` + mediaB64 + `"}}]`, `document media type "application/zip" is not supported`},
		{"malformed document base64", `[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"%%%"}}]`, "document source data is not valid base64"},
		{"content document", `[{"type":"document","source":{"type":"content","content":[]}}]`, `document source type "content" is not supported`},
		{"tool_result content a number", `[{"type":"tool_result","tool_use_id":"tu1","content":42}]`, "invalid tool_result content"},
		{"tool_result content an object", `[{"type":"tool_result","tool_use_id":"tu1","content":{"data":"` + mediaB64 + `"}}]`, "invalid tool_result content"},
		{"bad image inside a tool_result", `[{"type":"tool_result","tool_use_id":"tu1","content":[` + imageJSON("image/tiff", mediaB64) + `]}]`, `image media type "image/tiff"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (&Proxy{}).buildConverseInputFromAnthropic(oneHourModel, mediaRequest(t, tc.content))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), mediaB64, "the payload is not echoed")
		})
	}

	t.Run("on the wire", func(t *testing.T) {
		rec := &bedrockRecorder{status: http.StatusOK, reply: []byte(converseAnswer)}
		h := bedrockBridgeHarness(t, rec, oneHourModel)
		resp, out := h.post("/anthropic/primary/v1/messages",
			`{"model":"claude","max_tokens":64,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(out))
		var env struct {
			Error struct{ Type, Message string } `json:"error"`
		}
		require.NoError(t, json.Unmarshal(out, &env))
		assert.Equal(t, "invalid_request_error", env.Error.Type)
		assert.Contains(t, env.Error.Message, "url image sources are not supported")
		rec.mu.Lock()
		defer rec.mu.Unlock()
		assert.Nil(t, rec.body, "Bedrock is not called")
	})
}

// No path puts the base64 payload (or the raw block JSON) into a text block.
func TestAnthropicBridge_NoBase64AsText(t *testing.T) {
	content := converseFor(t, mediaRequest(t, `[`+imageJSON("image/png", mediaB64)+`,`+
		`{"type":"tool_result","tool_use_id":"tu1","content":[`+imageJSON("image/jpeg", mediaB64)+`,{"type":"thinking","thinking":"`+mediaB64+`"}]},`+
		`{"type":"tool_result","tool_use_id":"tu2","content":[`+imageJSON("image/gif", mediaB64)+`]},`+
		`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"`+mediaB64+`"}}]`))
	var texts []string
	for _, c := range content {
		switch v := c.(type) {
		case *types.ContentBlockMemberText:
			texts = append(texts, v.Value)
		case *types.ContentBlockMemberToolResult:
			for _, rc := range v.Value.Content {
				if tb, ok := rc.(*types.ToolResultContentBlockMemberText); ok {
					texts = append(texts, tb.Value)
				}
			}
		}
	}
	for _, s := range texts {
		assert.NotContains(t, s, mediaB64)
		assert.NotContains(t, s, `"source"`)
	}
	tr := content[1].(*types.ContentBlockMemberToolResult).Value
	require.Len(t, tr.Content, 1, "the image is kept, the thinking block dropped")
	assert.IsType(t, &types.ToolResultContentBlockMemberImage{}, tr.Content[0])
}

func TestAnthropicBridge_UnknownBlocksLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	content := converseFor(t, &AnthropicMessagesRequest{Messages: []AnthropicMessage{
		{Role: "assistant", Content: json.RawMessage(`[{"type":"thinking","thinking":"hmm","signature":"s"},{"type":"redacted_thinking","data":"x"},{"type":"text","text":"answer"}]`)},
	}})
	require.Len(t, content, 1)
	assert.Equal(t, "answer", content[0].(*types.ContentBlockMemberText).Value)

	converseFor(t, mediaRequest(t, `[{"type":"made_up_block"},{"type":"tool_result","tool_use_id":"t","content":[{"type":"search_result"}]}]`))

	logged := buf.String()
	for _, typ := range []string{"thinking", "redacted_thinking", "made_up_block", "search_result"} {
		assert.Contains(t, logged, `"type":"`+typ+`"`)
	}
	assert.Equal(t, 4, strings.Count(logged, `not supported on Bedrock, dropped"`), logged)
	assert.NotContains(t, logged, "hmm", "block content is never logged")
}

// TAS-44: a cache_control on an image block puts the cache point right after it.
func TestAnthropicBridge_CachePointAfterImage(t *testing.T) {
	content := converseFor(t, mediaRequest(t, `[`+
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"`+mediaB64+`"},"cache_control":{"type":"ephemeral","ttl":"1h"}},`+
		`{"type":"text","text":"describe it"}]`))
	require.Len(t, content, 3)
	assert.IsType(t, &types.ContentBlockMemberImage{}, content[0])
	cp, ok := content[1].(*types.ContentBlockMemberCachePoint)
	require.True(t, ok, "got %T", content[1])
	assert.Equal(t, types.CacheTTLOneHour, cp.Value.Ttl)
	assert.IsType(t, &types.ContentBlockMemberText{}, content[2])
}

// Streaming and buffered requests send Bedrock the same Converse body for
// a text+image request, and the image goes out as bytes.
func TestAnthropicBridge_ImageStreamAndBufferedMatch(t *testing.T) {
	msgs := `"messages":[{"role":"user","content":[{"type":"text","text":"what is this?"},` + imageJSON("image/png", mediaB64) + `]}]`

	buffered := &bedrockRecorder{status: http.StatusOK, reply: []byte(converseAnswer)}
	h := bedrockBridgeHarness(t, buffered, oneHourModel)
	resp, out := h.post("/anthropic/primary/v1/messages", `{"model":"claude","max_tokens":64,`+msgs+`}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))

	streamed := &bedrockRecorder{reply: bedrockStream(t, "a logo", `{}`)}
	h = bedrockBridgeHarness(t, streamed, oneHourModel)
	resp, out = h.post("/anthropic/primary/v1/messages", `{"model":"claude","max_tokens":64,"stream":true,`+msgs+`}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))

	buffered.mu.Lock()
	streamed.mu.Lock()
	defer buffered.mu.Unlock()
	defer streamed.mu.Unlock()
	assert.True(t, strings.HasSuffix(buffered.path, "/converse"), buffered.path)
	assert.True(t, strings.HasSuffix(streamed.path, "/converse-stream"), streamed.path)
	assert.JSONEq(t, string(buffered.body), string(streamed.body))
	assert.Contains(t, string(buffered.body), `{"image":{"format":"png","source":{"bytes":"`+mediaB64+`"}}}`)
}
