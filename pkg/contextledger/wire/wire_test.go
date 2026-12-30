package wire

import (
	"bytes"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func hash(b byte) []byte { return bytes.Repeat([]byte{b}, 16) }

func ptr[T any](v T) *T { return &v }

// fullCall has a value in every column.
func fullCall() *Call {
	at := time.Date(2026, 12, 23, 9, 30, 0, 123456000, time.UTC)
	return &Call{
		Call: &models.LedgerCall{
			CallID: hash(1), CalledAt: at, RequestID: "req", EdgeID: "edge-1",
			AppID: 1, UserID: 2, SessionID: "s", ThreadID: "agent", TurnID: "turn",
			LLMID: 3, Vendor: "anthropic", Model: "claude-x", WireFormat: contextledger.FormatAnthropic,
			FPVersion: 1, KeyID: 7, TaxonomyVersionID: 5,
			Delta: contextledger.DeltaRewrite, ParentCallID: hash(2), KeptBlocks: 1, StaticCallID: hash(3), StaticBlocks: 1, MessageBlocks: 2,
			StaticSet: hash(4), StaticDigest: hash(5), StaticDigestReceived: hash(6), ChainHash: hash(7), ChainHashReceived: hash(8),
			SettingsDigest: hash(9), SettingsDigestReceived: hash(10), PromptCacheKey: hash(11), PromptCacheKeyReceived: hash(12),
			CacheMarkers:   []contextledger.CacheMarker{{Part: contextledger.MarkerInMessages, Block: 1, TTLSeconds: 3600}},
			UncachedTokens: 13, CacheReadTokens: 14, CacheWriteTokens: 16, CacheWrite1hTokens: 15, OutputTokens: 18, ReasoningTokens: ptr(int64(17)),
		},
		Blocks: []*models.LedgerBlock{{
			CallID: hash(1), CalledAt: at, Part: contextledger.PartInput, Ordinal: 1, Kind: contextledger.KindToolResult, Role: contextledger.RoleUser,
			Name: "Read", Fingerprint: hash(13), ChainHash: hash(14), ToolRef: hash(15)[:contextledger.ToolRefSize], Bytes: 100, Tokens: 25, Apportioned: true,
			CategoryID: contextledger.CategoryUserInput, Source: contextledger.SourceModel, ClassifierLLMID: ptr(uint(4)), Confidence: ptr(float32(0.5)),
		}},
		Tools: []models.ToolSighting{{Server: "docs", Tool: "search", HashVersion: 1, Hash: hash(16), Flags: []string{contextledger.FlagBidi}},
			{Tool: "Read", HashVersion: 1, Hash: hash(17)}},
		Files: []models.FileSighting{{Name: "CLAUDE.md", HashVersion: 2, Hash: hash(19), PathHash: hash(20), Confidence: "high",
			Flags: []string{contextledger.FlagBidi, contextledger.FlagChanged, contextledger.FlagHidden, contextledger.FlagPartial, contextledger.FlagTags, contextledger.FlagCombined, contextledger.FlagCut}},
			{Name: "style.md", HashVersion: 2, Hash: hash(21), PathHash: hash(22), Confidence: "low"}},
		AgentType: "claude_code", SpanID: hash(18)[:8],
		IntegrityCaller: models.IntegrityCaller{TraceSession: "declared", EndUser: "end user", OnBehalfOf: "subject"},
	}
}

func send(t *testing.T, c *Call) *pb.LedgerCallProto {
	t.Helper()
	msg, err := proto.Marshal(ToProto(c))
	require.NoError(t, err)
	return unmarshal(t, msg)
}

func unmarshal(t *testing.T, msg []byte) *pb.LedgerCallProto {
	t.Helper()
	p := &pb.LedgerCallProto{}
	require.NoError(t, proto.Unmarshal(msg, p))
	return p
}

func TestRoundTrip(t *testing.T) {
	full := fullCall()
	for _, v := range []any{*full.Call, *full.Blocks[0]} { // a new column must be added here, and to the message
		for i, rv := 0, reflect.ValueOf(v); i < rv.NumField(); i++ {
			if rv.Type().Field(i).Name == "EdgeNamespace" { // the hub's own
				continue
			}
			require.False(t, rv.Field(i).IsZero(), "%T.%s", v, rv.Type().Field(i).Name)
		}
	}
	got, err := FromProto(send(t, full), "edge-1")
	require.NoError(t, err)
	assert.Equal(t, full, got)

	full.Tools = nil // files alone say whose they are too
	got, err = FromProto(send(t, full), "edge-1")
	require.NoError(t, err)
	assert.Equal(t, full, got)

	// What a call does not have stays NULL.
	first := fullCall()
	c, b := first.Call, first.Blocks[0]
	first.Tools, first.Files, first.AgentType, first.SpanID, first.IntegrityCaller = nil, nil, "", nil, models.IntegrityCaller{}
	c.Delta, c.ParentCallID, c.KeptBlocks, c.ReasoningTokens, c.CacheMarkers = contextledger.DeltaFirst, nil, 0, nil, nil
	c.StaticDigestReceived, c.ChainHashReceived, c.SettingsDigestReceived, c.PromptCacheKey, c.PromptCacheKeyReceived = nil, nil, nil, nil, nil
	b.Part, b.ChainHash, b.ToolRef, b.ClassifierLLMID, b.Confidence = contextledger.PartOutput, nil, nil, nil, nil
	got, err = FromProto(send(t, first), "edge-1")
	require.NoError(t, err)
	assert.Equal(t, first, got)
}

// A tool name is the client's. One the column does not take is cut on the edge.
func TestToProto_LongName(t *testing.T) {
	c := fullCall()
	c.Blocks[0].Name = "a\x00" + strings.Repeat("é", 300)
	got, err := FromProto(send(t, c), "edge-1")
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got.Blocks[0].Name), 255)
	assert.NotContains(t, got.Blocks[0].Name, "\x00")
}

// Tool definitions the hub does not take are left out, never the call's rows.
func TestFromProto_ToolDefinitions(t *testing.T) {
	long := strings.Repeat("x", 256)
	for name, c := range map[string]struct {
		change func(p *pb.LedgerCallProto)
		want   int
	}{
		"no version":     {func(p *pb.LedgerCallProto) { p.ToolPinVersion = 0 }, 0},
		"version":        {func(p *pb.LedgerCallProto) { p.ToolPinVersion = 1 << 20 }, 0},
		"agent type":     {func(p *pb.LedgerCallProto) { p.AgentType = long[:65] }, 0},
		"no agent type":  {func(p *pb.LedgerCallProto) { p.AgentType = "" }, 2},
		"span":           {func(p *pb.LedgerCallProto) { p.SpanId = []byte{1} }, 2},
		"nil":            {func(p *pb.LedgerCallProto) { p.ToolDefinitions[0] = nil }, 1},
		"server":         {func(p *pb.LedgerCallProto) { p.ToolDefinitions[0].Server = long }, 1},
		"tool":           {func(p *pb.LedgerCallProto) { p.ToolDefinitions[0].Tool = "a\x00" }, 1},
		"no name":        {func(p *pb.LedgerCallProto) { p.ToolDefinitions[1].Tool = "" }, 1},
		"hash":           {func(p *pb.LedgerCallProto) { p.ToolDefinitions[0].Hash = nil }, 1},
		"flag":           {func(p *pb.LedgerCallProto) { p.ToolDefinitions[0].Flags[0] = long[:33] }, 1},
		"too many flags": {func(p *pb.LedgerCallProto) { p.ToolDefinitions[0].Flags = strings.Split("a,b,c,d,e,f,g,h,i", ",") }, 1},
	} {
		p := send(t, fullCall())
		c.change(p)
		got, err := FromProto(p, "edge-1")
		require.NoError(t, err, name)
		assert.Len(t, got.Tools, c.want, name)
		assert.Len(t, got.Blocks, 1, name)
		assert.Contains(t, []int{0, 8}, len(got.SpanID), name)
	}
}

// Nor instruction files, of which a name must not be a path.
func TestFromProto_InstructionFiles(t *testing.T) {
	long := strings.Repeat("x", 256)
	file := func(change func(f *pb.InstructionFileProto)) func(*pb.LedgerCallProto) {
		return func(p *pb.LedgerCallProto) { change(p.InstructionFiles[0]) }
	}
	for name, c := range map[string]struct {
		change func(p *pb.LedgerCallProto)
		want   int
	}{
		"no version":     {func(p *pb.LedgerCallProto) { p.InstructionFileVersion = 0 }, 0},
		"version":        {func(p *pb.LedgerCallProto) { p.InstructionFileVersion = 1 << 20 }, 0},
		"no tools":       {func(p *pb.LedgerCallProto) { p.ToolDefinitions, p.ToolPinVersion = nil, 0 }, 2},
		"nil":            {func(p *pb.LedgerCallProto) { p.InstructionFiles[0] = nil }, 1},
		"no name":        {file(func(f *pb.InstructionFileProto) { f.Name = "" }), 1},
		"long name":      {file(func(f *pb.InstructionFileProto) { f.Name = long }), 1},
		"path":           {file(func(f *pb.InstructionFileProto) { f.Name = "work/CLAUDE.md" }), 1},
		"Windows path":   {file(func(f *pb.InstructionFileProto) { f.Name = `C:\CLAUDE.md` }), 1},
		"hash":           {file(func(f *pb.InstructionFileProto) { f.Hash = nil }), 1},
		"path hash":      {file(func(f *pb.InstructionFileProto) { f.PathHash = []byte{1} }), 1},
		"confidence":     {file(func(f *pb.InstructionFileProto) { f.Confidence = "sure" }), 1},
		"flag":           {file(func(f *pb.InstructionFileProto) { f.Flags[0] = long[:33] }), 1},
		"too many flags": {file(func(f *pb.InstructionFileProto) { f.Flags = strings.Split("a,b,c,d,e,f,g,h,i", ",") }), 1},
	} {
		p := send(t, fullCall())
		c.change(p)
		got, err := FromProto(p, "edge-1")
		require.NoError(t, err, name)
		assert.Len(t, got.Files, c.want, name)
		assert.Len(t, got.Blocks, 1, name)
		assert.Equal(t, "claude_code", got.AgentType, name)
	}
}

// Administrators read the names, whatever an edge sent.
func TestFromProto_InstructionFileNames(t *testing.T) {
	p := send(t, fullCall())
	p.InstructionFiles[0].Name, p.InstructionFiles[1].Name = "CLAUDE\u202e.md", "a\n\x1b[2K.md"
	got, err := FromProto(p, "edge-1")
	require.NoError(t, err)
	require.Len(t, got.Files, 2)
	assert.Equal(t, "CLAUDE<U+202E>.md", got.Files[0].Name)
	assert.Equal(t, "a<U+000A><U+001B>[2K.md", got.Files[1].Name)
}

// An edge gives only the flags it has: whether a file needs approval is for the
// hub to say, and another word says nothing.
func TestFromProto_Flags(t *testing.T) {
	p := send(t, fullCall())
	p.InstructionFiles[1].Flags = []string{models.FlagNotApproved, contextledger.FlagPath, "a\x1b[2K"}
	p.ToolDefinitions[1].Flags = []string{models.FlagNotApproved}
	got, err := FromProto(p, "edge-1")
	require.NoError(t, err)
	require.Len(t, got.Files, 2)
	require.Len(t, got.Tools, 2)
	assert.Equal(t, []string{contextledger.FlagPath}, got.Files[1].Flags)
	assert.Empty(t, got.Tools[1].Flags)
}

// The hub has the limit of an edge too: of more files it takes those that hide
// something first, and the rest of the call.
func TestFromProto_TooManyInstructionFiles(t *testing.T) {
	p := send(t, fullCall())
	p.InstructionFiles = p.InstructionFiles[:0]
	hash := make([]byte, len(contextledger.Hash{}))
	for i := range contextledger.MaxFiles + 10 {
		p.InstructionFiles = append(p.InstructionFiles, &pb.InstructionFileProto{Name: fmt.Sprint(i, ".md"), Hash: hash, PathHash: hash, Confidence: "low"})
	}
	p.InstructionFiles[contextledger.MaxFiles+3].Flags = []string{contextledger.FlagTags}
	p.InstructionFiles[contextledger.MaxFiles+9].Flags = []string{contextledger.FlagPath}
	got, err := FromProto(p, "edge-1")
	require.NoError(t, err)
	assert.Len(t, got.Blocks, 1)
	require.Len(t, got.Files, contextledger.MaxFiles)
	assert.Equal(t, []string{"0.md", "509.md", "515.md", "521.md"},
		[]string{got.Files[0].Name, got.Files[509].Name, got.Files[510].Name, got.Files[511].Name})
}

func TestFromProto_Refuses(t *testing.T) {
	long := strings.Repeat("x", 256)
	for name, change := range map[string]func(p *pb.LedgerCallProto){
		"no time":            func(p *pb.LedgerCallProto) { p.CalledAt = nil },
		"bad time":           func(p *pb.LedgerCallProto) { p.CalledAt.Nanos = -1 },
		"no session":         func(p *pb.LedgerCallProto) { p.SessionId = "" },
		"long session":       func(p *pb.LedgerCallProto) { p.SessionId = long },
		"long thread":        func(p *pb.LedgerCallProto) { p.ThreadId = long },
		"long turn":          func(p *pb.LedgerCallProto) { p.TurnId = long },
		"long vendor":        func(p *pb.LedgerCallProto) { p.Vendor = long },
		"long model":         func(p *pb.LedgerCallProto) { p.Model = long },
		"long name":          func(p *pb.LedgerCallProto) { p.Blocks[0].Name = long },
		"NUL":                func(p *pb.LedgerCallProto) { p.TurnId = "a\x00" },
		"not UTF-8":          func(p *pb.LedgerCallProto) { p.TurnId = "a\xff" },
		"format":             func(p *pb.LedgerCallProto) { p.WireFormat = "new" },
		"call id":            func(p *pb.LedgerCallProto) { p.CallId = nil },
		"short hash":         func(p *pb.LedgerCallProto) { p.ChainHashReceived = []byte{1} },
		"empty hash":         func(p *pb.LedgerCallProto) { p.PromptCacheKey = []byte{} },
		"long tool ref":      func(p *pb.LedgerCallProto) { p.Blocks[0].ToolRef = hash(15) },
		"short tool ref":     func(p *pb.LedgerCallProto) { p.Blocks[0].ToolRef = []byte{1} },
		"version":            func(p *pb.LedgerCallProto) { p.FpVersion = math.MaxUint32 },
		"delta":              func(p *pb.LedgerCallProto) { p.Delta = 4 },
		"first, with parent": func(p *pb.LedgerCallProto) { p.Delta = uint32(contextledger.DeltaFirst) },
		"no parent":          func(p *pb.LedgerCallProto) { p.ParentCallId = nil },
		"kept":               func(p *pb.LedgerCallProto) { p.KeptBlocks = 3 },
		"tokens":             func(p *pb.LedgerCallProto) { p.OutputTokens = math.MaxUint64 },
		"markers":            func(p *pb.LedgerCallProto) { p.CacheMarkers = make([]*pb.CacheMarkerProto, 9) },
		"marker part":        func(p *pb.LedgerCallProto) { p.CacheMarkers[0].Part = "x" },
		"block part":         func(p *pb.LedgerCallProto) { p.Blocks[0].Part = 4 },
		"block count":        func(p *pb.LedgerCallProto) { p.Blocks[0].Tokens = math.MaxUint32 },
		"category":           func(p *pb.LedgerCallProto) { p.Blocks[0].CategoryId = 1 << 20 },
		"no chain":           func(p *pb.LedgerCallProto) { p.Blocks[0].ChainHash = nil },
		"block twice":        func(p *pb.LedgerCallProto) { p.Blocks = append(p.Blocks, p.Blocks[0]) },
		"many blocks":        func(p *pb.LedgerCallProto) { p.Blocks = make([]*pb.LedgerBlockProto, contextledger.MaxBlocks+1) },
	} {
		p := send(t, fullCall())
		change(p)
		_, err := FromProto(p, "edge-1")
		assert.Error(t, err, name)
	}
	_, err := FromProto(send(t, fullCall()), long)
	assert.Error(t, err, "edge id")
	_, err = FromProto(nil, "edge-1")
	assert.Error(t, err)
}
