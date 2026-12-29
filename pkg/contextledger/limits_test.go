package contextledger

import (
	"runtime"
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
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		req, err := ReadRequest(c.format, body)
		runtime.ReadMemStats(&after)
		used := after.TotalAlloc - before.TotalAlloc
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
