// Package wire converts context ledger rows to and from the messages an edge
// sends them in (proto.LedgerCallProto).
package wire

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Call is a call as the hub stores it, with its blocks.
type Call = models.LedgerCallRows

// ToProto is the message for a call. Names are cut to what their columns take.
func ToProto(call *Call) *pb.LedgerCallProto {
	c, blocks := call.Call, call.Blocks
	p := &pb.LedgerCallProto{
		CallId: c.CallID, CalledAt: timestamppb.New(c.CalledAt), RequestId: c.RequestID,
		AppId: uint32(c.AppID), UserId: uint32(c.UserID), SessionId: c.SessionID, ThreadId: c.ThreadID, TurnId: c.TurnID,
		LlmId: uint32(c.LLMID), Vendor: c.Vendor, Model: models.BoundTraceIdentity(c.Model), WireFormat: c.WireFormat,
		FpVersion: uint32(c.FPVersion), KeyId: uint32(c.KeyID), TaxonomyVersionId: uint32(c.TaxonomyVersionID),
		Delta: uint32(c.Delta), ParentCallId: c.ParentCallID, KeptBlocks: uint32(c.KeptBlocks), StaticCallId: c.StaticCallID,
		StaticBlocks: uint32(c.StaticBlocks), MessageBlocks: uint32(c.MessageBlocks),
		StaticSet: c.StaticSet, StaticDigest: c.StaticDigest, StaticDigestReceived: c.StaticDigestReceived,
		ChainHash: c.ChainHash, ChainHashReceived: c.ChainHashReceived,
		SettingsDigest: c.SettingsDigest, SettingsDigestReceived: c.SettingsDigestReceived,
		PromptCacheKey: c.PromptCacheKey, PromptCacheKeyReceived: c.PromptCacheKeyReceived,
		UncachedTokens: uint64(c.UncachedTokens), CacheReadTokens: uint64(c.CacheReadTokens), CacheWriteTokens: uint64(c.CacheWriteTokens),
		CacheWrite_1HTokens: uint64(c.CacheWrite1hTokens), OutputTokens: uint64(c.OutputTokens),
		Blocks: make([]*pb.LedgerBlockProto, len(blocks)),
	}
	if c.ReasoningTokens != nil {
		n := uint64(*c.ReasoningTokens)
		p.ReasoningTokens = &n
	}
	for _, m := range c.CacheMarkers {
		p.CacheMarkers = append(p.CacheMarkers, &pb.CacheMarkerProto{Part: string(m.Part), Block: uint32(m.Block), TtlSeconds: uint32(m.TTLSeconds)})
	}
	for i, b := range blocks {
		out := &pb.LedgerBlockProto{
			Part: uint32(b.Part), Ordinal: uint32(b.Ordinal), Kind: uint32(b.Kind), Role: uint32(b.Role), Name: models.BoundTraceIdentity(b.Name),
			Fingerprint: b.Fingerprint, ChainHash: b.ChainHash, ToolRef: b.ToolRef,
			Bytes: uint32(b.Bytes), Tokens: uint32(b.Tokens), Apportioned: b.Apportioned,
			CategoryId: uint32(b.CategoryID), Source: uint32(b.Source), Confidence: b.Confidence,
		}
		if b.ClassifierLLMID != nil {
			id := uint32(*b.ClassifierLLMID)
			out.ClassifierLlmId = &id
		}
		p.Blocks[i] = out
	}
	if len(call.Tools)+len(call.Files) > 0 {
		p.AgentType, p.SpanId = call.AgentType, call.SpanID
		p.TraceSession, p.EndUser, p.OnBehalfOf = call.TraceSession, call.EndUser, call.OnBehalfOf
	}
	if len(call.Tools) > 0 {
		p.ToolPinVersion = uint32(call.Tools[0].HashVersion)
		p.ToolDefinitions = make([]*pb.ToolDefinitionProto, len(call.Tools))
		for i, t := range call.Tools {
			p.ToolDefinitions[i] = &pb.ToolDefinitionProto{Server: t.Server, Tool: t.Tool, Hash: t.Hash, Flags: t.Flags}
		}
	}
	if len(call.Files) > 0 {
		p.InstructionFileVersion = uint32(call.Files[0].HashVersion)
		p.InstructionFiles = make([]*pb.InstructionFileProto, len(call.Files))
		for i, f := range call.Files {
			p.InstructionFiles[i] = &pb.InstructionFileProto{Name: f.Name, Hash: f.Hash, PathHash: f.PathHash, Confidence: f.Confidence, Flags: f.Flags}
		}
	}
	return p
}

const (
	maxAgentType = 64 // ToolDefinitionPin.AgentType
	maxFlags     = 8  // of a definition or file; PinVersion 1 has three, FilesVersion 1 eight
	maxFlag      = 32
)

// readSightings gives c the tool definitions and instruction files of p. What
// their columns do not take is left out: the call's rows do not depend on it.
func readSightings(c *Call, p *pb.LedgerCallProto) {
	r := reader{}
	agentType := r.text("agent_type", p.AgentType, maxAgentType)
	if r.bad != "" {
		return
	}
	readTools(c, p)
	readFiles(c, p)
	if len(c.Tools)+len(c.Files) > 0 {
		c.AgentType = agentType
		if len(p.SpanId) == len(agenttrace.SpanID{}) {
			c.SpanID = p.SpanId
		}
		c.IntegrityCaller = models.IntegrityCaller{TraceSession: models.BoundTraceIdentity(p.TraceSession),
			EndUser: models.BoundTraceIdentity(p.EndUser), OnBehalfOf: models.BoundTraceIdentity(p.OnBehalfOf)}
	}
}

// flags are the ones an edge can give. Any other has no meaning here, or is only
// Studio's to give.
func (r *reader) flags(v []string) (out []string) {
	if len(v) > maxFlags {
		r.fail("flags")
		return nil
	}
	for _, f := range v {
		out = append(out, r.text("flags", f, maxFlag))
	}
	return contextledger.KnownFlags(out)
}

func readFiles(c *Call, p *pb.LedgerCallProto) {
	r := reader{}
	version := r.number("instruction_file_version", p.InstructionFileVersion, 1, math.MaxInt16)
	if r.bad != "" {
		return
	}
	files := p.InstructionFiles
	if n := len(files); n > contextledger.MaxFiles { // no edge of ours sends so many
		files = contextledger.LimitFiles(slices.Clone(files), contextledger.MaxFiles, (*pb.InstructionFileProto).GetFlags)
		log.Warn().Int("left_out", n-len(files)).Msg("Context ledger: an edge sent a call with too many instruction files; those that hide something stay")
	}
	for _, f := range files {
		r := reader{}
		s := models.FileSighting{Name: r.text("name", f.GetName(), 255), HashVersion: int16(version), Hash: r.hash("hash", f.GetHash()),
			PathHash: r.hash("path_hash", f.GetPathHash()), Flags: r.flags(f.GetFlags()), Confidence: f.GetConfidence()}
		// A directory must not get into the table.
		if s.Name == "" || strings.ContainsAny(s.Name, `/\`) {
			r.fail("name")
		}
		switch contextledger.Confidence(s.Confidence) {
		case contextledger.ConfidenceHigh, contextledger.ConfidenceLow:
		default:
			r.fail("confidence")
		}
		if r.bad == "" {
			s.Name = contextledger.VisibleName(s.Name) // an edge of ours sent it so
			c.Files = append(c.Files, s)
		}
	}
}

func readTools(c *Call, p *pb.LedgerCallProto) {
	r := reader{}
	version := r.number("tool_pin_version", p.ToolPinVersion, 1, math.MaxInt16)
	if r.bad != "" {
		return
	}
	for _, t := range p.ToolDefinitions[:min(len(p.ToolDefinitions), contextledger.MaxBlocks)] {
		r := reader{}
		s := models.ToolSighting{Server: r.text("server", t.GetServer(), 255), Tool: r.text("tool", t.GetTool(), 255),
			HashVersion: int16(version), Hash: r.hash("hash", t.GetHash()), Flags: r.flags(t.GetFlags())}
		if r.bad == "" && s.Server+s.Tool != "" {
			c.Tools = append(c.Tools, s)
		}
	}
}

// FromProto is the call an edge sent, or an error when the ledger's columns do
// not take it or its parts do not fit together. The caller leaves such a call
// out: a value that was cut or changed could make it part of another session.
func FromProto(p *pb.LedgerCallProto, edgeID string) (*Call, error) {
	if p == nil || p.CalledAt == nil || p.CalledAt.CheckValid() != nil {
		return nil, errors.New("no time")
	}
	if len(p.Blocks) > contextledger.MaxBlocks || len(p.CacheMarkers) > contextledger.MaxCacheMarkers {
		return nil, fmt.Errorf("%d blocks, %d cache markers", len(p.Blocks), len(p.CacheMarkers))
	}
	r := reader{}
	c := models.LedgerCall{
		CallID: r.hash("call_id", p.CallId), CalledAt: p.CalledAt.AsTime(),
		RequestID: r.text("request_id", p.RequestId, 64), EdgeID: r.text("edge_id", edgeID, 255),
		AppID: uint(p.AppId), UserID: uint(p.UserId),
		SessionID: r.text("session_id", p.SessionId, 255), ThreadID: r.text("thread_id", p.ThreadId, 255), TurnID: r.text("turn_id", p.TurnId, 255),
		LLMID: uint(p.LlmId), Vendor: r.text("vendor", p.Vendor, 64), Model: r.text("model", p.Model, 255),
		WireFormat: r.text("wire_format", p.WireFormat, 32),
		FPVersion:  int16(r.number("fp_version", p.FpVersion, 1, math.MaxInt16)), KeyID: int32(r.number("key_id", p.KeyId, 1, math.MaxInt32)),
		TaxonomyVersionID: uint(p.TaxonomyVersionId),

		Delta:        contextledger.Delta(r.number("delta", p.Delta, uint32(contextledger.DeltaFirst), uint32(contextledger.DeltaRewrite))),
		ParentCallID: r.optional("parent_call_id", p.ParentCallId), KeptBlocks: r.count("kept_blocks", p.KeptBlocks),
		StaticCallID: r.hash("static_call_id", p.StaticCallId),
		StaticBlocks: r.count("static_blocks", p.StaticBlocks), MessageBlocks: r.count("message_blocks", p.MessageBlocks),

		StaticSet: r.hash("static_set", p.StaticSet), StaticDigest: r.hash("static_digest", p.StaticDigest),
		StaticDigestReceived: r.optional("static_digest_received", p.StaticDigestReceived),
		ChainHash:            r.hash("chain_hash", p.ChainHash), ChainHashReceived: r.optional("chain_hash_received", p.ChainHashReceived),
		SettingsDigest: r.hash("settings_digest", p.SettingsDigest), SettingsDigestReceived: r.optional("settings_digest_received", p.SettingsDigestReceived),
		PromptCacheKey:         r.optional("prompt_cache_key", p.PromptCacheKey),
		PromptCacheKeyReceived: r.optional("prompt_cache_key_received", p.PromptCacheKeyReceived),

		UncachedTokens: r.tokens("uncached_tokens", p.UncachedTokens), CacheReadTokens: r.tokens("cache_read_tokens", p.CacheReadTokens),
		CacheWriteTokens: r.tokens("cache_write_tokens", p.CacheWriteTokens), CacheWrite1hTokens: r.tokens("cache_write_1h_tokens", p.CacheWrite_1HTokens),
		OutputTokens: r.tokens("output_tokens", p.OutputTokens),
	}
	if p.ReasoningTokens != nil {
		n := r.tokens("reasoning_tokens", *p.ReasoningTokens)
		c.ReasoningTokens = &n
	}
	switch {
	case c.SessionID == "":
		r.fail("session_id")
	case (c.Delta == contextledger.DeltaFirst) != (c.ParentCallID == nil), c.ParentCallID == nil && c.KeptBlocks != 0, c.KeptBlocks > c.MessageBlocks:
		r.fail("delta")
	}
	switch c.WireFormat {
	case contextledger.FormatAnthropic, contextledger.FormatOpenAI, contextledger.FormatOpenAIResponses, contextledger.FormatGoogleAI:
	default:
		r.fail("wire_format")
	}
	for _, m := range p.CacheMarkers {
		switch part := contextledger.MarkerPart(m.Part); part {
		case contextledger.MarkerOnRequest, contextledger.MarkerInStatic, contextledger.MarkerInMessages:
			c.CacheMarkers = append(c.CacheMarkers, contextledger.CacheMarker{Part: part, Block: r.count("cache_markers", m.Block), TTLSeconds: r.count("cache_markers", m.TtlSeconds)})
		default:
			r.fail("cache_markers")
		}
	}

	type position struct {
		part    contextledger.Part
		ordinal int
	}
	seen := make(map[position]bool, len(p.Blocks))
	blocks := make([]*models.LedgerBlock, len(p.Blocks))
	for i, b := range p.Blocks {
		out := &models.LedgerBlock{
			CallID: c.CallID, CalledAt: c.CalledAt,
			Part:    contextledger.Part(r.number("part", b.Part, uint32(contextledger.PartStatic), uint32(contextledger.PartOutput))),
			Ordinal: r.count("ordinal", b.Ordinal),
			Kind:    contextledger.Kind(r.number("kind", b.Kind, uint32(contextledger.KindToolDef), uint32(contextledger.KindOther))),
			Role:    contextledger.Role(r.number("role", b.Role, uint32(contextledger.RoleNone), uint32(contextledger.RoleAssistant))),
			Name:    r.text("name", b.Name, 255), Fingerprint: r.hash("fingerprint", b.Fingerprint),
			ChainHash: r.optional("chain_hash", b.ChainHash), ToolRef: r.toolRef(b.ToolRef),
			Bytes: r.count("bytes", b.Bytes), Tokens: r.count("tokens", b.Tokens), Apportioned: b.Apportioned,
			CategoryID: contextledger.CategoryID(r.number("category_id", b.CategoryId, 1, math.MaxInt16)),
			Source:     contextledger.Source(r.number("source", b.Source, uint32(contextledger.SourceRule), uint32(contextledger.SourceModel))),
			Confidence: b.Confidence,
		}
		if b.ClassifierLlmId != nil {
			id := uint(*b.ClassifierLlmId)
			out.ClassifierLLMID = &id
		}
		at := position{out.Part, out.Ordinal}
		if (out.Part == contextledger.PartInput) != (out.ChainHash != nil) || seen[at] {
			r.fail("blocks")
		}
		seen[at] = true
		blocks[i] = out
	}
	if r.bad != "" {
		return nil, fmt.Errorf("invalid %s", r.bad)
	}
	call := &Call{Call: &c, Blocks: blocks}
	readSightings(call, p)
	return call, nil
}

// reader checks values against the ledger's columns and keeps the name of the
// first that does not fit. The values themselves are the client's.
type reader struct{ bad string }

func (r *reader) fail(field string) {
	if r.bad == "" {
		r.bad = field
	}
}

func (r *reader) hash(field string, v []byte) []byte {
	if len(v) != len(contextledger.Hash{}) {
		r.fail(field)
	}
	return v
}

func (r *reader) optional(field string, v []byte) []byte {
	if v == nil {
		return nil
	}
	return r.hash(field, v)
}

func (r *reader) toolRef(v []byte) []byte {
	if v != nil && len(v) != contextledger.ToolRefSize {
		r.fail("tool_ref")
	}
	return v
}

func (r *reader) text(field, v string, size int) string {
	if len(v) > size || !utf8.ValidString(v) || strings.IndexByte(v, 0) >= 0 {
		r.fail(field)
	}
	return v
}

func (r *reader) number(field string, v, low, high uint32) uint32 {
	if v < low || v > high {
		r.fail(field)
	}
	return v
}

func (r *reader) count(field string, v uint32) int {
	return int(r.number(field, v, 0, math.MaxInt32))
}

func (r *reader) tokens(field string, v uint64) int64 {
	if v > math.MaxInt64 {
		r.fail(field)
	}
	return int64(v)
}
