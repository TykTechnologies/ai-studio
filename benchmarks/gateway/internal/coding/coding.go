// Package coding generates synthetic coding-agent sessions as Anthropic
// Messages requests: many sessions at once, each request resending its whole
// history plus a few new blocks, with sub-agents, user turns and compactions.
//
// A generator holds the shape of every session, not its text. A block's text
// is a function of the session's history id and the block's position, so a
// block is byte-identical every time it is resent and unique otherwise, and
// thousands of long sessions fit in memory.
package coding

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
)

// Spec sizes the sessions. Nothing is defaulted except Seed, so a scenario
// file says everything it assumes.
type Spec struct {
	// Seed makes the sessions. 0 picks one when the scenario is resolved and
	// records it in the manifest: two runs on one database must not send the
	// same sessions.
	Seed uint64 `yaml:"seed" json:"seed"`
	// Sessions is how many threads are open at once on each arm (a sub-agent
	// is a thread). They take turns, so a thread's calls are Sessions divided
	// by the arm's rate apart; keep that well above the response time.
	Sessions int `yaml:"sessions" json:"sessions"`
	// A thread is compacted or ends when its messages hold a number of blocks
	// drawn log-uniformly from [MinBlocks, MaxBlocks]. The mean over calls is
	// about (MinBlocks+MaxBlocks)/4.
	MinBlocks int `yaml:"min_blocks" json:"min_blocks"`
	MaxBlocks int `yaml:"max_blocks" json:"max_blocks"`
	// Tools and StaticBytes are the number of tool definitions and the total
	// size of the tools and system prompt, which every session shares.
	Tools       int `yaml:"tools" json:"tools"`
	StaticBytes int `yaml:"static_bytes" json:"static_bytes"`
	// TextBytes and ResultBytes are the mean sizes of text and tool call
	// blocks, and of tool results. Sizes are exponential, capped at 10 times
	// the mean.
	TextBytes   int `yaml:"text_bytes" json:"text_bytes"`
	ResultBytes int `yaml:"result_bytes" json:"result_bytes"`
	// ParallelShare of the calls answer 2 to ParallelMax tool calls at once,
	// the others one.
	ParallelShare float64 `yaml:"parallel_share" json:"parallel_share"`
	ParallelMax   int     `yaml:"parallel_max" json:"parallel_max"`
	// TurnShare of the calls start a new user prompt.
	TurnShare float64 `yaml:"turn_share" json:"turn_share"`
	// SubagentShare of the threads are sub-agents of another thread. They
	// end at a quarter of the length of a main thread.
	SubagentShare float64 `yaml:"subagent_share" json:"subagent_share"`
	// OpenCodeShare of the main threads send OpenCode's headers, whose
	// sub-agents are child sessions; the others send Claude Code's, whose
	// sub-agents share the session.
	OpenCodeShare float64 `yaml:"opencode_share" json:"opencode_share"`
}

const (
	sizeCap     = 10 // a block is at most this many times its mean size
	summaryText = 4  // a compaction's summary is this many mean texts long
	maxTools    = 1000
	maxSessions = 100_000
	maxBlocks   = 10_000     // of max_blocks: one request resends them all
	maxHeld     = 50_000_000 // of sessions * max_blocks, held in memory: up to 600 MB
	maxParallel = 100
	maxMean     = 1 << 20 // of the byte sizes; keeps the filler in memory
	spread      = 1 << 16 // offsets into the filler at which a block can start
)

// maxBlock is the size of the largest block a session can have.
func (s Spec) maxBlock() int { return sizeCap * max(summaryText*s.TextBytes, s.ResultBytes) }

// Validate reports the first setting that cannot be used.
func (s Spec) Validate() error {
	switch {
	case s.Sessions < 1:
		return errors.New("coding: sessions must be at least 1")
	case s.MinBlocks < 8 || s.MaxBlocks < s.MinBlocks:
		return errors.New("coding: need 8 <= min_blocks <= max_blocks")
	case s.Sessions > maxSessions || s.MaxBlocks > maxBlocks:
		return fmt.Errorf("coding: at most %d sessions and %d max_blocks", maxSessions, maxBlocks)
	case s.Sessions*s.MaxBlocks > maxHeld:
		return fmt.Errorf("coding: sessions times max_blocks can be at most %d", maxHeld)
	case s.ParallelMax > maxParallel:
		return fmt.Errorf("coding: parallel_max can be at most %d", maxParallel)
	case s.Tools < 1 || s.StaticBytes < 1 || s.TextBytes < 1 || s.ResultBytes < 1:
		return errors.New("coding: tools, static_bytes, text_bytes and result_bytes must be set")
	case s.Tools > maxTools:
		return fmt.Errorf("coding: at most %d tools", maxTools)
	case max(s.StaticBytes, s.TextBytes, s.ResultBytes) > maxMean:
		return fmt.Errorf("coding: static_bytes, text_bytes and result_bytes can be at most %d", maxMean)
	case s.ParallelShare > 0 && s.ParallelMax < 2:
		return errors.New("coding: parallel_share needs parallel_max of at least 2")
	}
	for _, v := range []float64{s.ParallelShare, s.TurnShare, s.SubagentShare, s.OpenCodeShare} {
		if !(v >= 0 && v <= 1) { // also refuses NaN
			return errors.New("coding: shares must be between 0 and 1")
		}
	}
	return nil
}

// Call is one request of a session.
type Call struct {
	Body   []byte
	Header map[string]string
	// Blocks is every block in the request, NewBlocks those that no earlier
	// call of the thread sent. A thread's first call counts them all.
	Blocks, NewBlocks int
	// AnswerBlocks is how many blocks the mock is asked to answer with; the
	// thread's next call resends as many, unless its history is replaced.
	AnswerBlocks int
}

type kind uint8

const (
	text kind = iota
	toolUse
	toolResult
)

type block struct {
	kind kind
	user bool  // role: user, else assistant
	size int32 // bytes of filler
	ref  int32 // toolResult: the position of its toolUse
}

type thread struct {
	opencode                       bool
	session, agent, parent, prompt string
	history                        uint64 // names the block texts; new after a compaction
	limit                          int
	blocks                         []block
	sent                           int  // blocks the previous call had; 0 before the first
	compacting                     bool // the previous call was the compaction
	answer                         answer
}

// answer is the response to a thread's latest call.
type answer struct {
	text  bool
	tools int
}

func (a answer) blocks() int {
	if a.text {
		return a.tools + 1
	}
	return a.tools
}

// profile makes the mock give this answer.
func (a answer) profile() string {
	return fmt.Sprintf("tool_calls=%d,no_text=%t", a.tools, !a.text)
}

func (t *thread) subagent() bool { return t.agent != "" || t.parent != "" }

// Generator produces the calls of one arm. It is safe for concurrent use, but
// only a single caller gets a reproducible order.
type Generator struct {
	mu      sync.Mutex
	spec    Spec
	model   string
	rng     *rand.Rand
	threads []*thread
	next    int
	filler  string
	static  string // the system and tools members of the body
	nStatic int
}

// New returns a generator of model's sessions. Generators with another salt
// (the arm's name) produce other sessions of the same distribution.
func New(spec Spec, model, salt string) (*Generator, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	h := spec.Seed
	for _, c := range []byte(salt) {
		h = (h ^ uint64(c)) * 1099511628211
	}
	g := &Generator{spec: spec, model: model, rng: rand.New(rand.NewPCG(spec.Seed, h)), nStatic: spec.Tools + 1}
	g.filler = filler(max(spec.StaticBytes, spec.maxBlock()) + spread)
	g.static = g.renderStatic()
	g.threads = make([]*thread, spec.Sessions)
	for i := range g.threads {
		// Start mid-session, as traffic at a random moment would be. A call
		// is more likely to belong to a long thread, which turns the
		// log-uniform limit into a uniform one.
		t := g.open()
		lo, hi := g.limits(t)
		t.limit = lo + g.rng.IntN(hi-lo+1)
		for at := g.rng.IntN(t.limit); len(t.blocks) < at; {
			g.step(t)
		}
		g.threads[i] = t
	}
	return g, nil
}

// Next advances the next thread by one call and renders it.
func (g *Generator) Next() Call {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.next
	g.next = (g.next + 1) % len(g.threads)
	t := g.threads[i]

	class := "main"
	if t.subagent() {
		class = "subagent"
	}
	switch {
	case t.sent == 0: // the first call sends the history as it is
	case t.compacting && g.rng.IntN(2) == 0, len(t.blocks) >= t.limit && t.subagent():
		t = g.open()
		g.threads[i] = t
		class = "main"
		if t.subagent() {
			class = "subagent"
		}
	case t.compacting:
		// The history is replaced by its summary.
		t.compacting, t.sent = false, 0
		t.history, t.limit = g.rng.Uint64(), g.limit(t)
		t.blocks = append(t.blocks[:0], g.text(true, summaryText*g.spec.TextBytes))
		t.answer = g.answer()
		c := g.render(t, class)
		c.NewBlocks -= g.nStatic // the tools and system prompt did not change
		return c
	case len(t.blocks) >= t.limit:
		t.compacting = true
		class = "compaction"
		g.step(t)
		t.blocks = append(t.blocks, g.text(true, g.spec.TextBytes))
		t.answer = answer{text: true} // the summary
	default:
		g.step(t)
	}
	return g.render(t, class)
}

// open starts a new session, or a sub-agent of a running one.
func (g *Generator) open() *thread {
	t := &thread{history: g.rng.Uint64(), prompt: g.uuid()}
	var parent *thread
	if g.rng.Float64() < g.spec.SubagentShare {
		for try := 0; try < 16 && parent == nil; try++ {
			if p := g.threads[g.rng.IntN(len(g.threads))]; p != nil && !p.subagent() {
				parent = p
			}
		}
	}
	switch {
	case parent == nil:
		t.opencode = g.rng.Float64() < g.spec.OpenCodeShare
		t.session = g.sessionID(t.opencode)
	case parent.opencode:
		t.opencode, t.prompt = true, parent.prompt
		t.session, t.parent = g.sessionID(true), parent.session
	default:
		t.prompt = parent.prompt
		t.session, t.agent = parent.session, "a"+g.hex(8)
	}
	t.limit = g.limit(t)
	t.blocks = append(t.blocks, g.text(true, g.spec.TextBytes))
	t.answer = g.answer()
	return t
}

func (g *Generator) limits(t *thread) (lo, hi int) {
	lo, hi = g.spec.MinBlocks, g.spec.MaxBlocks
	if t.subagent() {
		lo, hi = max(lo/4, 2), max(hi/4, 2)
	}
	return lo, hi
}

func (g *Generator) limit(t *thread) int {
	lo, hi := g.limits(t)
	return int(float64(lo) * math.Pow(float64(hi)/float64(lo), g.rng.Float64()))
}

// step appends the previous response and the client's answer to it: tool
// calls and their results, or a final text and the next prompt.
func (g *Generator) step(t *thread) {
	a := t.answer
	t.answer = g.answer()
	if a.tools == 0 {
		t.blocks = append(t.blocks, g.text(false, g.spec.TextBytes), g.text(true, g.spec.TextBytes))
		if !t.subagent() {
			t.prompt = g.uuid()
		}
		return
	}
	if a.text {
		t.blocks = append(t.blocks, g.text(false, g.spec.TextBytes))
	}
	first := len(t.blocks)
	for range a.tools {
		t.blocks = append(t.blocks, block{kind: toolUse, size: g.size(g.spec.TextBytes)})
	}
	for i := range a.tools {
		t.blocks = append(t.blocks, block{kind: toolResult, user: true, size: g.size(g.spec.ResultBytes), ref: int32(first + i)})
	}
}

// answer draws the response to a call: a final text, or tool calls with or
// without a text before them.
func (g *Generator) answer() answer {
	if g.rng.Float64() < g.spec.TurnShare {
		return answer{text: true}
	}
	a := answer{text: g.rng.IntN(2) == 0, tools: 1}
	if g.rng.Float64() < g.spec.ParallelShare {
		a.tools = 2 + g.rng.IntN(g.spec.ParallelMax-1)
	}
	return a
}

func (g *Generator) text(user bool, mean int) block {
	return block{kind: text, user: user, size: g.size(mean)}
}

func (g *Generator) size(mean int) int32 {
	return int32(min(g.rng.ExpFloat64(), sizeCap) * float64(mean))
}

func (g *Generator) render(t *thread, class string) Call {
	n := len(g.static) + 256
	for _, b := range t.blocks {
		n += int(b.size) + 160
	}
	b := make([]byte, 0, n)
	b = append(b, `{"model":`...)
	b = strconv.AppendQuote(b, g.model)
	b = append(b, `,"max_tokens":32000,"stream":true,`...)
	b = append(b, g.static...)
	b = append(b, `,"messages":[`...)
	for i, bl := range t.blocks {
		switch {
		case i == 0 || t.blocks[i-1].user != bl.user:
			if i > 0 {
				b = append(b, `]},`...)
			}
			role := `{"role":"assistant","content":[`
			if bl.user {
				role = `{"role":"user","content":[`
			}
			b = append(b, role...)
		default:
			b = append(b, ',')
		}
		b = g.appendBlock(b, t.history, i, bl)
	}
	b = append(b, `]}]}`...)

	c := Call{Body: b, Header: header(t, class), Blocks: g.nStatic + len(t.blocks), AnswerBlocks: t.answer.blocks()}
	c.Header[mockllm.ProfileHeader] = t.answer.profile()
	c.NewBlocks = len(t.blocks) - t.sent
	if t.sent == 0 {
		c.NewBlocks = c.Blocks
	}
	t.sent = len(t.blocks)
	return c
}

func (g *Generator) appendBlock(b []byte, history uint64, i int, bl block) []byte {
	id := func(b []byte, i int) []byte {
		b = strconv.AppendUint(b, history, 36)
		b = append(b, '_')
		return strconv.AppendInt(b, int64(i), 10)
	}
	switch bl.kind {
	case toolUse:
		b = append(b, `{"type":"tool_use","id":"toolu_`...)
		b = id(b, i)
		b = append(b, `","name":"`...)
		b = append(b, toolName((int(history%97)+i)%g.spec.Tools)...)
		b = append(b, `","input":{"command":"`...)
	case toolResult:
		b = append(b, `{"type":"tool_result","tool_use_id":"toolu_`...)
		b = id(b, int(bl.ref))
		b = append(b, `","content":[{"type":"text","text":"`...)
	default:
		b = append(b, `{"type":"text","text":"`...)
	}
	// The id makes the text unique; the offset only varies the filler.
	b = id(b, i)
	b = append(b, ' ')
	at := int((history + uint64(i)*7919) % spread)
	b = append(b, g.filler[at:at+int(bl.size)]...)
	switch bl.kind {
	case toolUse:
		b = append(b, `"}}`...)
	case toolResult:
		b = append(b, `"}]}`...)
	default:
		b = append(b, `"}`...)
	}
	return b
}

// renderStatic is the part every session sends alike: a third of it the
// system prompt, the rest the tool definitions.
func (g *Generator) renderStatic() string {
	system := g.spec.StaticBytes / 3
	perTool := (g.spec.StaticBytes - system) / g.spec.Tools
	b := []byte(`"system":[{"type":"text","text":"You are a coding agent. `)
	b = append(b, g.filler[:system]...)
	b = append(b, `"}],"tools":[`...)
	for i := range g.spec.Tools {
		if i > 0 {
			b = append(b, ',')
		}
		b = fmt.Appendf(b, `{"name":%q,"description":"%s","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}`,
			toolName(i), g.filler[i:i+max(perTool-150, 0)])
	}
	return string(append(b, ']'))
}

func toolName(i int) string { return "tool_" + strconv.Itoa(i) }

// header is what the harness sends (pkg/agentident reads it).
func header(t *thread, class string) map[string]string {
	if t.opencode {
		h := map[string]string{"User-Agent": "opencode/2.6.6", "X-Opencode-Session-Id": t.session}
		if t.parent != "" {
			h["X-Opencode-Parent-Session-Id"] = t.parent
		}
		return h
	}
	h := map[string]string{
		"User-Agent":                  "claude-cli/2.1.355 (external, cli)",
		"X-Claude-Code-Session-Id":    t.session,
		"X-Claude-Code-Prompt-Id":     t.prompt,
		"X-Claude-Code-Request-Class": class,
	}
	if t.agent != "" {
		h["X-Claude-Code-Agent-Id"] = t.agent
	}
	if class == "compaction" {
		h["X-Claude-Code-Compaction"] = "auto"
	}
	return h
}

func (g *Generator) hex(n int) string {
	var b [16]byte
	binary.LittleEndian.PutUint64(b[:], g.rng.Uint64())
	binary.LittleEndian.PutUint64(b[8:], g.rng.Uint64())
	return hex.EncodeToString(b[:n])
}

func (g *Generator) uuid() string {
	h := g.hex(16)
	return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-a" + h[17:20] + "-" + h[20:]
}

func (g *Generator) sessionID(opencode bool) string {
	if opencode {
		return "ses_" + g.hex(12)
	}
	return g.uuid()
}

// filler is n bytes of words that need no JSON escaping, the same every time.
func filler(n int) string {
	const letters = "etaoinshrdlucmfwypvbgkjqxz0123456789_/.(){};=<>"
	rng := rand.New(rand.NewPCG(1, 1))
	b := make([]byte, n)
	word := 0
	for i := range b {
		if word == 0 {
			b[i], word = ' ', 2+rng.IntN(9)
			continue
		}
		b[i] = letters[min(rng.IntN(len(letters)), rng.IntN(len(letters)))]
		word--
	}
	return string(b)
}
