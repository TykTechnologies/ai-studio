package contextledger

import (
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The memory a body takes to read is bounded by its size, however many parts it
// has.
func TestReadRequest_Memory(t *testing.T) {
	const size, most = 4 << 20, 160 << 20 // of all allocations, not at once
	namespace := `{"type":"namespace","name":"` + strings.Repeat("n", 250) + `","tools":[`
	for i, c := range []struct{ format, start, part, end string }{
		{FormatAnthropic, `{"tools":[`, `{"name":"t"}`, `]}`},
		{FormatAnthropic, `{"tools":[`, `{}`, `]}`},
		{FormatAnthropic, `{"system":[`, `{}`, `]}`},
		{FormatAnthropic, `{"messages":[`, `{"content":"a"}`, `]}`},
		{FormatAnthropic, `{"messages":[{"content":[`, `{}`, `]}]}`},
		{FormatAnthropic, `{"messages":[{"content":[{"type":"tool_result","content":[`, `1`, `]}]}]}`},
		{FormatAnthropic, `{"other":[`, `{}`, `]}`},
		{FormatOpenAI, `{"tools":[`, `{"name":"t"}`, `]}`},
		{FormatOpenAI, `{"messages":[`, `{"content":"a"}`, `]}`},
		{FormatOpenAI, `{"messages":[{"tool_calls":[`, `{}`, `]}]}`},
		{FormatOpenAIResponses, `{"tools":[`, `{"name":"t"}`, `]}`},
		{FormatOpenAIResponses, `{"tools":[` + namespace, `{"name":"t"}`, `]}]}`},
		{FormatOpenAIResponses, `{"tools":[` + namespace, `{}`, `]}]}`},
		{FormatOpenAIResponses, `{"input":[`, `{"type":"a"}`, `]}`},
		{FormatOpenAIResponses, `{"input":[{"type":"additional_tools","tools":[` + namespace, `{"name":"t"}`, `]}]}]}`},
		{FormatGoogleAI, `{"tools":[{"functionDeclarations":[`, `{}`, `]}]}`},
		{FormatGoogleAI, `{"contents":[{"parts":[`, `{}`, `]}]}`},
	} {
		n := (size - len(c.start) - len(c.end)) / (len(c.part) + 1)
		body := []byte(c.start + strings.Repeat(c.part+",", n-1) + c.part + c.end)
		var req *Request
		var err error
		used := allocated(func() { req, err = ReadRequest(c.format, body) })
		assert.Less(t, used, uint64(most), "%d", i)
		assert.ErrorIs(t, err, ErrTooLarge, "%d", i)
		assert.ErrorIs(t, err, ErrNotCovered, "%d", i)
		assert.Nil(t, req, "%d", i)
	}
}

func TestReadRequest_MaxBlocks(t *testing.T) {
	body := func(tools, messages int) []byte {
		return []byte(`{"tools":[` + strings.TrimSuffix(strings.Repeat(`{"name":"t"},`, tools), ",") + `],"messages":[` +
			strings.TrimSuffix(strings.Repeat(`{"content":"a"},`, messages), ",") + `]}`)
	}
	req, err := ReadRequest(FormatAnthropic, body(100, MaxBlocks-100))
	require.NoError(t, err)
	assert.Len(t, req.Static, 100)
	assert.Len(t, req.Messages, MaxBlocks-100)
	_, err = ReadRequest(FormatAnthropic, body(100, MaxBlocks-99))
	assert.ErrorIs(t, err, ErrTooLarge)
	_, err = ReadResponse(FormatAnthropic, []byte(`{"content":[`+strings.Repeat(`{},`, MaxBlocks)+`{}]}`))
	assert.ErrorIs(t, err, ErrTooLarge)
}

// JSON in a text has the limit too, and what else is wrong with it does not end
// the read.
func TestReadRequest_TextOverTheLimit(t *testing.T) {
	read := func(arguments string) error {
		body, err := json.Marshal(map[string]any{"messages": []any{map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "c", "type": "function", "function": map[string]any{"name": "Bash", "arguments": arguments}},
		}}}})
		require.NoError(t, err)
		_, err = ReadRequest(FormatOpenAI, body)
		return err
	}
	assert.ErrorIs(t, read(`{"a":[`+strings.Repeat("1,", maxValues)+`1]}`), ErrTooLarge)
	assert.NoError(t, read(`{"a":`))
	assert.NoError(t, read(strings.Repeat("[", maxDepth+2)))
}

func TestDefinitions_TooLarge(t *testing.T) {
	values := strings.Repeat("1,", maxValues) + "1"
	for name, b := range map[string]Block{
		"a tool":      {Kind: KindToolDef, Name: "t", Body: `{"name":"t","a":[` + values + `]}`},
		"found tools": {Kind: KindToolResult, found: true, Body: `[{"name":"t"},` + values + `]`},
	} {
		defs, err := Definitions([]Block{b}, MaxBlocks)
		assert.ErrorIs(t, err, ErrTooLarge, name)
		assert.Empty(t, defs, name)
		b.Body = "no JSON"
		_, err = Definitions([]Block{b}, MaxBlocks)
		assert.NoError(t, err, name)
	}
}

// allocated is how much f allocates, all together.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// So is that of a streamed answer, in however many events its parts come.
func TestReadStream_Memory(t *testing.T) {
	const size, most = 2 << 20, 160 << 20 // the size of one event; most is as for a request
	filled := func(start, part, end string) string {
		n := (size - len(start) - len(end)) / (len(part) + 1)
		return start + strings.Repeat(part+",", n-1) + part + end
	}
	numbered := func(start, part, end string) string {
		var b strings.Builder
		b.WriteString(start)
		for i := 0; b.Len() < size; i++ {
			fmt.Fprintf(&b, part+",", i)
		}
		return strings.TrimSuffix(b.String(), ",") + end
	}
	for i, c := range []struct{ format, event string }{
		{FormatGoogleAI, filled(`{"candidates":[{"content":{"parts":[`, `{}`, `]}}]}`)},
		{FormatGoogleAI, numbered(`{"candidates":[`, `{"index":%d}`, `]}`)},
		{FormatOpenAI, numbered(`{"choices":[`, `{"index":%d}`, `]}`)},
		{FormatOpenAI, numbered(`{"choices":[{"delta":{"tool_calls":[`, `{"index":%d}`, `]}}]}`)},
		{FormatOpenAI, filled(`{"choices":[{"delta":{"tool_calls":[`, `{"id":"a"}`, `]}}]}`)},
		// Each event is under the limits, all of them are not.
		{FormatAnthropic, filled(`{"type":"content_block_start","index":%d,"content_block":{"a":[`, `{}`, `]}}`)},
		{FormatOpenAIResponses, filled(`{"type":"response.output_item.done","output_index":%d,"item":{"a":[`, `{}`, `]}}`)},
	} {
		var events [][]byte
		for n := range 8 {
			events = append(events, []byte(strings.Replace(c.event, `index":%d`, fmt.Sprintf(`index":%d`, n), 1)))
		}
		var err error
		used := allocated(func() { _, err = ReadStream(c.format, slices.Values(events)) })
		assert.Less(t, used, uint64(most), "%d", i)
		assert.ErrorIs(t, err, ErrTooLarge, "%d", i)
	}
}

func TestReadStream_MaxBlocks(t *testing.T) {
	events := func(blocks int) (out [][]byte) {
		for i := range blocks {
			out = append(out, fmt.Appendf(nil, `{"type":"content_block_start","index":%d,"content_block":{"type":"text","text":"a"}}`, i))
		}
		return append(out, []byte(`{"type":"message_stop"}`))
	}
	blocks, err := ReadStream(FormatAnthropic, slices.Values(events(MaxBlocks)))
	require.NoError(t, err)
	assert.Len(t, blocks, MaxBlocks)
	_, err = ReadStream(FormatAnthropic, slices.Values(events(MaxBlocks+1)))
	assert.ErrorIs(t, err, ErrTooLarge)
}

// The limits are on what an answer has, not on how many events it comes in.
func TestReadStream_ManyEvents(t *testing.T) {
	events := [][]byte{[]byte(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)}
	for range maxValues / 4 {
		events = append(events, []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}`))
	}
	blocks, err := ReadStream(FormatAnthropic, slices.Values(append(events, []byte(`{"type":"message_stop"}`))))
	require.NoError(t, err)
	require.Len(t, blocks, 1)
	assert.Len(t, blocks[0].Body, maxValues/4)
}
