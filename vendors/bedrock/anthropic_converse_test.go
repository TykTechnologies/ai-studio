package bedrockVendor

import (
	"bytes"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSupportsOneHourCacheTTL(t *testing.T) {
	tests := []struct {
		modelID string
		want    bool
	}{
		{"anthropic.claude-3-7-sonnet-20250219-v1:0", false},
		{"us.anthropic.claude-3-7-sonnet-20250219-v1:0", false},
		{"us.anthropic.claude-3-5-sonnet-20241022-v2:0", false},
		{"anthropic.claude-3", false},
		{"anthropic.claude-3.5", false},
		{"anthropic.claude-sonnet-4-5-20250929-v1:0", true},
		{"global.anthropic.claude-opus-4-5-20251101-v1:0", true},
		{"arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc123", true},
		{"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-5-20250929-v1:0", true},
		{"arn:aws:bedrock:us-east-1::foundation-model/anthropic.claude-3-7-sonnet-20250219-v1:0", false},
		{"anthropic.claude-30-sonnet-v1:0", true},
		{"amazon.nova-lite-v1:0", false},
		{"apac.amazon.nova-pro-v1:0", false},
		{"global.amazon.nova-2-lite-v1:0", false},
		{"arn:aws:bedrock:us-east-1::foundation-model/amazon.nova-lite-v1:0", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.modelID, func(t *testing.T) {
			assert.Equal(t, tt.want, SupportsOneHourCacheTTL(tt.modelID))
		})
	}
}

func TestAnthropicMessagesToConverse_MediaBlocks(t *testing.T) {
	img := []byte("png-bytes")
	pdf := []byte("%PDF")
	msgs, _ := AnthropicMessagesToConverse([]AnthropicMsg{{Role: "user", Blocks: []AnthropicBlock{
		{Type: "image", ImageFormat: types.ImageFormatPng, Bytes: img, CachePoint: true},
		{Type: "document", DocFormat: types.DocumentFormatPdf, DocName: "report", Bytes: pdf},
		{Type: "tool_result", ToolUseID: "tu1", ResultBlocks: []AnthropicBlock{
			{Type: "text", Text: "see"},
			{Type: "text"}, // empty text is skipped
			{Type: "image", ImageFormat: types.ImageFormatJpeg, Bytes: img},
			{Type: "document", DocFormat: types.DocumentFormatTxt, DocName: "notes", Bytes: []byte("hi")},
		}},
		{Type: "tool_result", ToolUseID: "tu2", ResultText: "plain"},
	}}}, nil)
	require.Len(t, msgs, 1)
	c := msgs[0].Content
	require.Len(t, c, 5)

	im := c[0].(*types.ContentBlockMemberImage).Value
	assert.Equal(t, types.ImageFormatPng, im.Format)
	assert.Equal(t, img, im.Source.(*types.ImageSourceMemberBytes).Value)
	assert.IsType(t, &types.ContentBlockMemberCachePoint{}, c[1], "the cache point follows the image")

	doc := c[2].(*types.ContentBlockMemberDocument).Value
	assert.Equal(t, types.DocumentFormatPdf, doc.Format)
	assert.Equal(t, "report", aws.ToString(doc.Name))
	assert.Equal(t, pdf, doc.Source.(*types.DocumentSourceMemberBytes).Value)

	tr := c[3].(*types.ContentBlockMemberToolResult).Value.Content
	require.Len(t, tr, 3)
	assert.Equal(t, "see", tr[0].(*types.ToolResultContentBlockMemberText).Value)
	assert.Equal(t, types.ImageFormatJpeg, tr[1].(*types.ToolResultContentBlockMemberImage).Value.Format)
	assert.Equal(t, "notes", aws.ToString(tr[2].(*types.ToolResultContentBlockMemberDocument).Value.Name))

	plain := c[4].(*types.ContentBlockMemberToolResult).Value.Content
	require.Len(t, plain, 1, "no sub-blocks: the single text block of ResultText")
	assert.Equal(t, "plain", plain[0].(*types.ToolResultContentBlockMemberText).Value)
}

func TestAnthropicMessagesToConverse_UnknownTypeLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	msgs, _ := AnthropicMessagesToConverse([]AnthropicMsg{{Role: "user", Blocks: []AnthropicBlock{
		{Type: "thinking", Text: "secret", CachePoint: true},
		{Type: "text", Text: "hi"},
		{Type: "tool_result", ToolUseID: "t", ResultBlocks: []AnthropicBlock{{Type: "video"}}},
	}}}, nil)
	require.Len(t, msgs, 1)
	require.Len(t, msgs[0].Content, 2, "the unknown block and its cache point are dropped")
	assert.Contains(t, buf.String(), `"type":"thinking"`)
	assert.Contains(t, buf.String(), `"type":"video"`)
	assert.NotContains(t, buf.String(), "secret")
}
