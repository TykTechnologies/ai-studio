package wire

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
)

// What leaves the edge of real requests with instruction files has neither
// their text nor a directory.
func TestInstructionFiles_NoContent(t *testing.T) {
	for client, format := range map[string]string{"claude-code-2.1.358": contextledger.FormatAnthropic, "codex-cli-0.180.0": contextledger.FormatOpenAIResponses} {
		f, err := os.Open(filepath.Join("../../../testdata/agent_tracing/harness", client, "instructions.jsonl"))
		require.NoError(t, err)
		defer f.Close()
		entries := make(chan *capture.Entry, 1)
		rec := capture.New(func(e *capture.Entry) bool { entries <- e; return true }, capture.Options{})
		t.Cleanup(func() { _ = rec.Close(t.Context()) })
		key, err := contextledger.NewKey(3, make([]byte, contextledger.KeySize))
		require.NoError(t, err)
		rec.SetKey(key, 5)
		rec.SetToolPins(true)
		rec.SetInstructionFiles(true)
		lines, files := bufio.NewScanner(f), 0
		lines.Buffer(nil, 16<<20)
		for lines.Scan() {
			var r struct {
				Run  string
				Body json.RawMessage
			}
			require.NoError(t, json.Unmarshal(lines.Bytes(), &r))
			rec.Record(&capture.Call{Row: models.LedgerCall{AppID: 1, SessionID: r.Run, WireFormat: format, CalledAt: time.Now()},
				Request: r.Body, Response: func() ([]contextledger.Block, error) { return nil, nil }})
			var e *capture.Entry
			select {
			case e = <-entries:
			case <-time.After(10 * time.Second):
				t.Fatal("not recorded")
			}
			call := &Call{Call: &e.Call, Tools: e.Tools, Files: e.Files, AgentType: e.AgentType, SpanID: e.SpanID}
			for i := range e.Blocks {
				call.Blocks = append(call.Blocks, &e.Blocks[i].LedgerBlock)
			}
			msg, err := proto.Marshal(ToProto(call))
			require.NoError(t, err)
			for _, s := range []string{"/work", "repo", "svc", "RULE-", "ROOT-", "AGENTS-", "LOOKALIKE"} {
				assert.False(t, strings.Contains(string(msg), s), "%s %s: %s", client, r.Run, s)
			}
			got, err := FromProto(unmarshal(t, msg), "edge")
			require.NoError(t, err)
			assert.Equal(t, e.Files, got.Files)
			files += len(got.Files)
		}
		require.NoError(t, lines.Err())
		assert.Greater(t, files, 10, client)
	}
}
