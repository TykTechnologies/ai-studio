package segments

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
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
