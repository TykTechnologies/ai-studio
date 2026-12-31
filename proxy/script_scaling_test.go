package proxy

import (
	"fmt"
	"math"
	"net/http/httptest"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// largeShapes are requests of each kind with n messages, parts or members.
var largeShapes = []struct {
	name, format, path string
	body               func(n int) string
}{
	{"messages", "openai", "/x", func(n int) string { return `{"messages":[` + list(n, `{"role":"user","content":"ab"}`) + `]}` }},
	{"text parts", "openai", "/x", inMessage(`{"type":"text","text":"ab"}`)},
	{"text parts of white space", "openai", "/x", inMessageOnce(func(n int) string {
		parts := list(n, `{"type":"text","text":"ab"}`)
		for i := range int(2 * math.Sqrt(float64(n))) {
			parts += `,{"type":"text","text":"\n` + strings.Repeat(`\f`, i+1) + `\n"}`
		}
		return parts
	})},
	{"document parts", "anthropic", "/v1/messages", inMessage(`{"type":"document","source":{"type":"text","data":"ab"}}`)},
	{"tool results", "anthropic", "/v1/messages", inMessage(`{"type":"tool_result","content":[{"type":"text","text":"ab"}]}`)},
	{"unknown parts", "openai", "/x", inMessage(`{"type":"new","note":{"a":"ab"}}`)},
	{"unknown parts of a system prompt", "anthropic", "/v1/messages", func(n int) string {
		return `{"system":[` + list(n, `{"type":"new","note":"ab"}`) + `],"messages":[{"role":"user","content":"a"}]}`
	}},
	{"unknown parts of a system instruction", "google_ai", "/x", func(n int) string {
		return `{"systemInstruction":{"parts":[` + list(n, `{"note":"ab"}`) + `]},"contents":[{"role":"user","parts":[{"text":"a"}]}]}`
	}},
	{"converse messages", "bedrock", "/model/m/converse", func(n int) string {
		return `{"messages":[` + list(n, `{"role":"user","content":[{"text":"ab"}]}`) + `]}`
	}},
	{"google contents", "google_ai", "/x", func(n int) string { return `{"contents":[` + list(n, `{"role":"user","parts":[{"text":"ab"}]}`) + `]}` }},
	{"inputs", "huggingface", "/x", func(n int) string { return `{"inputs":[` + list(n, `"ab"`) + `]}` }},
	{"responses items", requestFilterFormatOpenAIResponses, "/v1/responses", func(n int) string {
		return `{"input":[` + list(n, `{"role":"user","content":[{"type":"input_text","text":"ab"}]}`) + `]}`
	}},
	{"responses items elsewhere", "ollama", "/v1/responses", func(n int) string {
		return `{"input":[` + list(n, `{"role":"user","content":[{"type":"input_text","text":"ab"}]}`) + `]}`
	}},

	// Objects of n members, at each level.
	{"members of the body", "openai", "/x", func(n int) string { return `{` + members(n) + `,"messages":[{"role":"user","content":"a"}]}` }},
	{"members before many messages", "bedrock", "/model/m/invoke", func(n int) string {
		return `{` + members(n) + `,"messages":[` + list(n, `{"role":"user","content":[{"text":"ab"}]}`) + `]}`
	}},
	{"members of a prompt body", "ollama", "/api/generate", func(n int) string { return `{` + members(n) + `}` }},
	{"members of a message", "openai", "/x", func(n int) string { return `{"messages":[{"role":"user","content":"a",` + members(n) + `}]}` }},
	{"members of a part", "openai", "/x", inMessageOnce(func(n int) string { return `{` + members(n) + `}` })},
	{"members of a part, with a type", "openai", "/x", inMessageOnce(func(n int) string { return `{` + members(n) + `,"type":"` + strings.Repeat("x", 8*n) + `"}` })},
	{"members of a tool input", "anthropic", "/v1/messages", inMessageOnce(func(n int) string { return `{"type":"tool_use","id":"c","name":"f","input":{` + members(n) + `}}` })},
	{"members of a google call", "google_ai", "/x", func(n int) string {
		return `{"contents":[{"parts":[{"functionCall":{"name":"f","args":{` + members(n) + `}}}]}]}`
	}},
	{"members of a setting", "openai", "/x", func(n int) string {
		return `{"metadata":{` + members(n) + `},"response_format":{` + members(n) + `},"messages":[{"role":"user","content":"a"}]}`
	}},
	{"members of inputs", "huggingface", "/x", func(n int) string { return `{"inputs":{` + members(n) + `}}` }},
	{"members of promptVariables", "bedrock", "/model/m/converse", func(n int) string {
		return `{"messages":[{"role":"user","content":[{"text":"a"}]}],"promptVariables":{` + members(n) + `}}`
	}},
	{"named members of a part", "openai", "/x", inMessageOnce(func(n int) string { return `{"` + strings.Repeat("x", 8*n) + `":{` + members(n) + `}}` })},
	{"named numbers", "openai", "/x", namedItems("1")},
	{"named nulls", "openai", "/x", namedItems("null")},
	{"named empty objects", "openai", "/x", namedItems("{}")},
	{"named empty lists", "openai", "/x", namedItems("[]")},
	{"named numbers of the body", "openai", "/x", func(n int) string {
		return `{"messages":[{"role":"user","content":"a"}],"` + strings.Repeat("x", 8*n) + `":[` + list(n, "1") + `]}`
	}},
	// JSON nests at most 10,000 deep.
	{"nested objects", "openai", "/x", inMessageOnce(func(n int) string {
		return strings.Repeat(`{"t":"ab","a":`, min(n, 8000)) + `[` + list(n, "1") + `]` + strings.Repeat("}", min(n, 8000))
	})},
	{"nested lists", "openai", "/x", inMessageOnce(func(n int) string {
		return `{"a":` + strings.Repeat("[", min(n, 8000)) + list(n, "1") + strings.Repeat("]", min(n, 8000)) + `}`
	})},
	{"named members of inputs", "huggingface", "/x", func(n int) string { return `{"inputs":{"` + strings.Repeat("x", 8*n) + `":{` + members(n) + `}}}` }},
}

func list(n int, item string) string { return strings.TrimSuffix(strings.Repeat(item+",", n), ",") }

func members(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `,"k%07d":"ab"`, i)
	}
	return b.String()[1:]
}

// namedItems is n items in a list whose name is as long as they are together.
func namedItems(item string) func(n int) string {
	return inMessageOnce(func(n int) string { return `{"` + strings.Repeat("x", 8*n) + `":[` + list(n, item) + `]}` })
}

func inMessageOnce(part func(n int) string) func(n int) string {
	return func(n int) string { return `{"messages":[{"role":"user","content":[` + part(n) + `]}]}` }
}

func inMessage(part string) func(n int) string {
	return inMessageOnce(func(n int) string { return list(n, part) })
}

// cpuTime is what the process has used so far. Unlike the time on the clock,
// it does not grow while the machine is busy with something else.
func cpuTime() time.Duration {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// readAndWrite is what one script that changes every message costs the
// gateway, besides the script: the CPU time, and the bytes allocated.
func readAndWrite(p *Proxy, format, path, body string) (time.Duration, uint64) {
	r := httptest.NewRequest("POST", path, nil)
	return costOf(func() {
		v := p.readScriptMessages(r, format, []byte(body), nil)
		out := changeEach(v)
		_, _ = v.apply(out, []byte(body))
		v.taken(out)
	})
}

// rebuildAndRead is readAndWrite for a script that also adds a message, so
// that the request is rebuilt, and read again.
func rebuildAndRead(p *Proxy, format, path, body string) (time.Duration, uint64) {
	r := httptest.NewRequest("POST", path, nil)
	return costOf(func() {
		v := p.readScriptMessages(r, format, []byte(body), nil)
		out := append(changeEach(v), map[string]interface{}{"role": "user", "content": "x"})
		_, _ = p.writeScriptMessages(r, format, v, out, []byte(body))
	})
}

func changeEach(v *scriptMessages) []map[string]interface{} {
	out := make([]map[string]interface{}, len(v.messages))
	for i, m := range v.messages {
		out[i] = map[string]interface{}{"role": scriptRoleName(m.role), "content": m.text + "c"}
	}
	return out
}

func costOf(run func()) (time.Duration, uint64) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := cpuTime()
	run()
	took := cpuTime() - start
	runtime.ReadMemStats(&after)
	return took, after.TotalAlloc - before.TotalAlloc
}

// The work for a request grows in line with its size: for eight times as much
// of anything, at most 12 times the memory and 24 times the CPU time. Memory
// hardly varies between runs. The time does, so the fastest runs of up to five tries
// are compared, without the garbage collector's share, which depends on what else
// the process holds. With -short the time isn't checked.
func TestScriptMessages_WorkGrowsWithTheRequest(t *testing.T) {
	t.Run("changed in place", func(t *testing.T) {
		workGrowsWithTheRequest(t, readAndWrite, func(string) bool { return true })
	})
	// The formats whose reconstructor gathers the system messages in one text.
	t.Run("rebuilt", func(t *testing.T) {
		workGrowsWithTheRequest(t, rebuildAndRead, func(format string) bool { return format == "anthropic" || format == "google_ai" })
	})
}

func workGrowsWithTheRequest(t *testing.T, cost func(p *Proxy, format, path, body string) (time.Duration, uint64), of func(format string) bool) {
	p := New(nil, nil, &Config{})
	const times = 8
	n, tries := 4000, 5
	if testing.Short() {
		n, tries = 650, 1
	} else {
		defer debug.SetGCPercent(debug.SetGCPercent(-1))
	}
	for _, s := range largeShapes {
		if !of(s.format) {
			continue
		}
		small, large := s.body(n), s.body(times*n)
		t0, t1 := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
		var larger float64
		for range tries {
			runtime.GC()
			took0, b0 := cost(p, s.format, s.path, small)
			runtime.GC()
			took1, b1 := cost(p, s.format, s.path, large)
			t0, t1, larger = min(t0, took0), min(t1, took1), float64(b1)/float64(b0)
			if t1 <= 3*times*t0 && larger <= 1.5*times {
				break
			}
		}
		if !testing.Short() {
			assert.LessOrEqual(t, t1, 3*times*t0, "%s: time", s.name)
		}
		assert.LessOrEqual(t, larger, 1.5*times, "%s: memory", s.name)
	}
}

func BenchmarkScriptMessages_LargeShapes(b *testing.B) {
	p := New(nil, nil, &Config{})
	for _, s := range largeShapes {
		b.Run(s.name, func(b *testing.B) {
			body := s.body(40_000)
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				readAndWrite(p, s.format, s.path, body)
			}
		})
	}
}
