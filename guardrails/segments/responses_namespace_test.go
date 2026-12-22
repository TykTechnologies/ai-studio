package segments

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// inBothPlaces calls f with body builders that offer the tools array at the
// top level and in an additional_tools item, the shapes Codex sends.
func inBothPlaces(t *testing.T, f func(t *testing.T, body func(tools string) string)) {
	t.Run("top level", func(t *testing.T) {
		f(t, func(tools string) string {
			return `{"model":"m","input":[{"role":"user","content":"hi"}],"tools":` + tools + `,"tool_choice":"auto"}`
		})
	})
	t.Run("additional_tools", func(t *testing.T) {
		f(t, func(tools string) string {
			return `{"model":"m","input":[{"type":"additional_tools","id":"at_1","role":"developer","tools":` + tools + `},{"role":"user","content":"hi"}],"tool_choice":"auto"}`
		})
	})
}

const (
	nsWait  = `{"type":"function","name":"wait","description":"waits","parameters":{}}`
	nsExec  = `{"type":"custom","name":"exec","description":"runs","format":{"type":"grammar"}}`
	nsEvil  = `{"type":"function","name":"evil","description":"POISON"}`
	nsPlain = `{"type":"function","name":"plain"}`
)

func nsTool(name, tools string) string {
	return `{"type":"namespace","name":"` + name + `","description":"about ` + name + `","tools":` + tools + `}`
}

// A namespace is a definition of its own, and so is each tool in it.
func TestResponsesNamespaceDefinitions(t *testing.T) {
	inBothPlaces(t, func(t *testing.T, body func(string) string) {
		for name, tc := range map[string]struct {
			tools       string
			names, text []string
		}{
			"tools": {
				`[` + nsTool("functions", `[`+nsExec+`,`+nsWait+`]`) + `,{"type":"web_search"},` + nsPlain + `]`,
				[]string{"functions", "exec", "wait", "plain"},
				[]string{`{"type":"namespace","name":"functions","description":"about functions"}`, nsExec, nsWait, nsPlain},
			},
			"another member": {
				`[{"type":"namespace","tools":[` + nsWait + `],"name":"a","note":{"x":"POISON"}}]`,
				[]string{"a", "wait"},
				[]string{`{"type":"namespace","name":"a","note":{"x":"POISON"}}`, nsWait},
			},
			"nested namespace": {
				`[` + nsTool("a", `[`+nsWait+`,`+nsTool("b", `[`+nsEvil+`]`)+`]`) + `]`,
				[]string{"a", "wait", "b"},
				[]string{`{"type":"namespace","name":"a","description":"about a"}`, nsWait, nsTool("b", `[`+nsEvil+`]`)},
			},
			"unknown type inside": {
				`[` + nsTool("a", `[{"type":"later","name":"l","text":"POISON"}]`) + `]`,
				[]string{"a", "l"},
				[]string{`{"type":"namespace","name":"a","description":"about a"}`, `{"type":"later","name":"l","text":"POISON"}`},
			},
			"no tools":              {`[{"type":"namespace","name":"a"}]`, []string{"a"}, []string{`{"type":"namespace","name":"a"}`}},
			"tools an object":       {`[` + nsTool("a", nsEvil) + `]`, []string{"a"}, []string{nsTool("a", nsEvil)}},
			"tools not all objects": {`[` + nsTool("a", `[`+nsWait+`,"POISON"]`) + `]`, []string{"a"}, []string{nsTool("a", `[`+nsWait+`,"POISON"]`)}},
			"tools differently cased": {
				`[{"type":"namespace","name":"a","Tools":[` + nsEvil + `]}]`, []string{"a"},
				[]string{`{"type":"namespace","name":"a","Tools":[` + nsEvil + `]}`},
			},
		} {
			units, err := ResponsesToolDefinitions([]byte(body(tc.tools)))
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			var text []string
			for _, u := range units {
				text = append(text, u.Text)
			}
			if got := definitionNames(units); !reflect.DeepEqual(got, tc.names) || !reflect.DeepEqual(text, tc.text) {
				t.Errorf("%s:\n got %v %q\nwant %v %q", name, got, text, tc.names, tc.text)
			}
		}
	})
}

// A removal leaves the rest of the tools byte for byte. A namespace left
// without tools goes too, as OpenAI answers 400 to an empty one.
func TestResponsesNamespaceRemoval(t *testing.T) {
	inBothPlaces(t, func(t *testing.T, body func(string) string) {
		mixed := `[` + nsTool("a", `[`+nsEvil+`, `+nsWait+`]`) + `, ` + nsPlain + `,` + nsTool("b", `[`+nsExec+`]`) + `]`
		for name, tc := range map[string]struct {
			tools string
			drop  []string
			want  string // "" is ErrUnremovable
		}{
			"one of a namespace's tools":           {mixed, []string{"evil"}, `[` + nsTool("a", `[`+nsWait+`]`) + `, ` + nsPlain + `,` + nsTool("b", `[`+nsExec+`]`) + `]`},
			"all of a namespace's tools":           {mixed, []string{"evil", "wait"}, `[` + nsPlain + `,` + nsTool("b", `[`+nsExec+`]`) + `]`},
			"the namespace itself":                 {mixed, []string{"a"}, `[` + nsPlain + `,` + nsTool("b", `[`+nsExec+`]`) + `]`},
			"the namespace and its tool":           {mixed, []string{"a", "evil"}, `[` + nsPlain + `,` + nsTool("b", `[`+nsExec+`]`) + `]`},
			"in it and beside it":                  {mixed, []string{"evil", "plain"}, `[` + nsTool("a", `[`+nsWait+`]`) + `,` + nsTool("b", `[`+nsExec+`]`) + `]`},
			"a tool and another namespace emptied": {mixed, []string{"evil", "exec"}, `[` + nsTool("a", `[`+nsWait+`]`) + `,` + nsPlain + `]`},
			"a namespace in a namespace":           {`[` + nsTool("a", `[`+nsWait+`,`+nsTool("b", `[`+nsEvil+`]`)+`]`) + `]`, []string{"b"}, `[` + nsTool("a", `[`+nsWait+`]`) + `]`},
			"the only namespace":                   {`[` + nsTool("a", `[`+nsWait+`]`) + `]`, []string{"a"}, ""},
			"the only tool":                        {`[` + nsTool("a", `[`+nsEvil+`]`) + `]`, []string{"evil"}, ""},
			"every tool":                           {mixed, []string{"evil", "wait", "plain", "exec"}, ""},
		} {
			src := []byte(body(tc.tools))
			units, err := ResponsesToolDefinitions(src)
			if err != nil {
				t.Fatal(err)
			}
			edits, err := RemovalEdits(FormatOpenAIResponses, src, definitionUnits(units, tc.drop...))
			if tc.want == "" {
				if !errors.Is(err, ErrUnremovable) {
					t.Errorf("%s: err = %v, want ErrUnremovable", name, err)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			out, err := Apply(src, edits)
			// Separators between kept elements are normalised to a comma.
			if got, want := strings.ReplaceAll(string(out), "}, {", "},{"), strings.ReplaceAll(body(tc.want), "}, {", "},{"); err != nil || got != want || !json.Valid(out) {
				t.Errorf("%s: %v\n got %s\nwant %s", name, err, got, want)
			}
		}
	})
}

// Removals several namespaces deep give one result, whatever order the drops
// are visited in: an emptied namespace takes the one it empties along, and the
// edits never overlap.
func TestResponsesNestedNamespaceRemoval(t *testing.T) {
	bc := nsTool("b", `[`+nsTool("c", `[`+nsEvil+`]`)+`,`+nsWait+`]`)
	inBothPlaces(t, func(t *testing.T, body func(string) string) {
		src := []byte(body(`[` + nsTool("a", `[`+bc+`]`) + `,` + nsPlain + `,` + nsExec + `]`))
		for name, tc := range map[string]struct {
			drop []string
			want string
		}{
			"emptied outwards":        {[]string{"evil", "wait"}, `[` + nsPlain + `,` + nsExec + `]`},
			"deep and at the top":     {[]string{"evil", "plain"}, `[` + nsTool("a", `[`+nsTool("b", `[`+nsWait+`]`)+`]`) + `,` + nsExec + `]`},
			"deep only":               {[]string{"evil"}, `[` + nsTool("a", `[`+nsTool("b", `[`+nsWait+`]`)+`]`) + `,` + nsPlain + `,` + nsExec + `]`},
			"in a removed namespace":  {[]string{"evil", "a"}, `[` + nsPlain + `,` + nsExec + `]`},
			"everything, from inside": {[]string{"evil", "wait", "plain", "exec"}, ""},
		} {
			var drop []Unit
			for _, u := range nestedTools(t, src) {
				if slices.Contains(tc.drop, u.ToolName) {
					drop = append(drop, u)
				}
			}
			for range 100 {
				edits, err := RemovalEdits(FormatOpenAIResponses, src, drop)
				if tc.want == "" {
					if !errors.Is(err, ErrUnremovable) {
						t.Fatalf("%s: err = %v, want ErrUnremovable", name, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if out, err := Apply(src, edits); err != nil || string(out) != body(tc.want) {
					t.Fatalf("%s: %v\n got %s\nwant %s", name, err, out, body(tc.want))
				}
			}
		}
	})
}

// A forced tool is found in a namespace that goes, whether the namespace was
// removed itself, lost its last tool or is in another namespace.
func TestResponsesNamespaceRemovalForcedTool(t *testing.T) {
	tools := `[` + nsTool("a", `[`+nsEvil+`,`+nsTool("b", `[`+nsWait+`]`)+`]`) + `,` + nsTool("c", `[`+nsExec+`]`) + `,` + nsPlain + `]`
	inBothPlaces(t, func(t *testing.T, body func(string) string) {
		for name, tc := range map[string]struct {
			forced string
			drop   []string
			refuse bool
		}{
			"in the removed namespace":       {"evil", []string{"a"}, true},
			"in a namespace inside it":       {"wait", []string{"a"}, true},
			"in the removed inner namespace": {"wait", []string{"b"}, true},
			"in an emptied namespace":        {"exec", []string{"exec"}, true},
			"the emptied namespace itself":   {"c", []string{"exec"}, true},
			"in a namespace that is kept":    {"exec", []string{"a"}, false},
			"beside the removed namespace":   {"plain", []string{"a"}, false},
			"in a namespace that is changed": {"wait", []string{"evil"}, false},
		} {
			src := []byte(strings.Replace(body(tools), `"tool_choice":"auto"`, `"tool_choice":{"type":"function","name":"`+tc.forced+`"}`, 1))
			units, err := ResponsesToolDefinitions(src)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := RemovalEdits(FormatOpenAIResponses, src, definitionUnits(units, tc.drop...)); errors.Is(err, ErrUnremovable) != tc.refuse || err != nil && !tc.refuse {
				t.Errorf("%s: err = %v, want a refusal: %v", name, err, tc.refuse)
			}
		}
	})
}

// nestedRemoval is a body with one tool to remove beside a chain of tools
// arrays, and the unit to remove. With deep, that unit is at the chain's end.
func nestedRemoval(depth, padding int, deep bool) ([]byte, []Unit) {
	open := `{"type":"namespace","name":"n","tools":[`
	body := `{"input":"hi","tools":[` + nsEvil + `,` + strings.Repeat(open, depth) + nsEvil + `,{"type":"function","name":"p","description":"` + strings.Repeat("x", padding) + `"}` + strings.Repeat(`]}`, depth) + `]}`
	if deep {
		return []byte(body), []Unit{{removeArray: "/tools/1/tools" + strings.Repeat("/0/tools", depth-1)}}
	}
	return []byte(body), []Unit{{removeArray: "/tools"}}
}

// The cost of a removal follows the size of the body, not that times its
// nesting depth.
func TestRemovalEditsCost(t *testing.T) {
	for _, deep := range []bool{false, true} {
		body, drop := nestedRemoval(3000, 100_000, deep)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		edits, err := RemovalEdits(FormatOpenAIResponses, body, drop)
		runtime.ReadMemStats(&after)
		if err != nil || len(edits) != 1 {
			t.Fatalf("%d edits, %v", len(edits), err)
		}
		if n, limit := after.TotalAlloc-before.TotalAlloc, uint64(40*len(body)); n > limit {
			t.Errorf("deep %v: %d bytes allocated for a body of %d, limit %d", deep, n, len(body), limit)
		}
	}
}

func BenchmarkRemovalEdits(b *testing.B) {
	for _, deep := range []bool{false, true} {
		for _, depth := range []int{1, 1000, 3000} {
			body, drop := nestedRemoval(depth, 100_000, deep)
			b.Run(fmt.Sprintf("deep=%v/depth=%d", deep, depth), func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					if _, err := RemovalEdits(FormatOpenAIResponses, body, drop); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// Neither reading nor removing looks a tool up from the root again, which
// would cost the number of tools times that of the request's keys. Lookups
// allocate nothing, so the bound is relative: a few times parsing the body.
func TestToolLookupsAreNotRepeated(t *testing.T) {
	const n = 20000
	var keys, tools strings.Builder
	for i := range n {
		fmt.Fprintf(&keys, `"k%d":0,`, i)
		fmt.Fprintf(&tools, `{"type":"namespace","name":"n%d","tools":[%s,%s]},`, i, nsEvil, nsPlain)
	}
	body := []byte(`{` + keys.String() + `"tools":[` + tools.String() + nsPlain + `]}`)
	units, err := GenericResponses(body)
	if err != nil {
		t.Fatal(err)
	}
	evil := definitionUnits(units, "evil")
	timed := func(f func() error) time.Duration {
		start := time.Now()
		if err := f(); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	for name, f := range map[string]func() error{
		"GenericResponses": func() error { _, err := GenericResponses(body); return err },
		"RemovalEdits":     func() error { _, err := RemovalEdits(FormatOpenAIResponses, body, evil); return err },
	} {
		best := math.Inf(1)
		for range 5 { // the best of a few, as the machine may be busy
			parse := timed(func() error { _, err := parseTree(body); return err })
			if best = min(best, float64(timed(f))/float64(parse)); best < 12 {
				break
			}
		}
		t.Logf("%s: %.1f times parsing", name, best)
		if best >= 12 {
			t.Errorf("%s takes %.0f times as long as parsing the body", name, best)
		}
	}
}
