package contextledger

import (
	"bufio"
	"encoding/json"
	"math/rand"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reference runs reference.py and returns a function that asks it.
func reference(t testing.TB) func(t testing.TB, format string, body []byte, response bool) want {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	cmd := exec.Command(python, "-B", "testdata/fp1/reference.py", "--serve")
	in, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		in.Close()
		_ = cmd.Wait()
	})
	ask, answer := json.NewEncoder(in), json.NewDecoder(bufio.NewReader(out))
	return func(t testing.TB, format string, body []byte, response bool) (w want) {
		require.NoError(t, ask.Encode(map[string]any{"format": format, "body": body, "response": response}))
		if err := answer.Decode(&w); err != nil {
			_ = cmd.Wait()
			require.NoError(t, err, stderr.String())
		}
		return w
	}
}

// mutator changes bodies at random, with parts of the vectors' bodies.
type mutator struct {
	*rand.Rand
	values []any
	keys   []string
}

func newMutator(vs []vector, seed int64) *mutator {
	m := &mutator{Rand: rand.New(rand.NewSource(seed)), values: []any{nil, true, "", number("1.50"), []any{}, &object{}}}
	var walk func(v any)
	walk = func(v any) {
		if a, ok := v.([]any); ok {
			for _, e := range a {
				walk(e)
			}
		}
		if o, ok := v.(*object); ok {
			for _, e := range o.members {
				m.keys = append(m.keys, e.key)
				walk(e.value)
			}
		}
		m.values = append(m.values, v)
	}
	for _, v := range mutable(vs) {
		walk(parseJSON([]byte(v.Body)))
	}
	return m
}

// mutable leaves out the vectors of deep nesting and those not covered.
func mutable(vs []vector) (out []vector) {
	for _, v := range vs {
		if !v.Want.NotCovered && !strings.Contains(v.Body, "[[[[") {
			out = append(out, v)
		}
	}
	return out
}

// mutate returns v with one change somewhere in it.
func (m *mutator) mutate(v any) any {
	pick := func() any { return m.values[m.Intn(len(m.values))] }
	switch v := v.(type) {
	case []any:
		if len(v) == 0 {
			return []any{pick()}
		}
		i, out := m.Intn(len(v)), slices.Clone(v)
		switch m.Intn(8) {
		case 0:
			return slices.Delete(out, i, i+1)
		case 1:
			return slices.Insert(out, i, v[m.Intn(len(v))])
		}
		out[i] = m.mutate(v[i])
		return out
	case *object:
		key := m.keys[m.Intn(len(m.keys))]
		if len(v.members) == 0 {
			return &object{members: []member{{key, pick()}}}
		}
		i, out := m.Intn(len(v.members)), &object{members: slices.Clone(v.members)}
		switch m.Intn(12) {
		case 0:
			out.members = slices.Delete(out.members, i, i+1)
		case 1:
			out.members[i].key = key // may repeat one
		case 2:
			out.members = slices.Insert(out.members, i, member{key, pick()})
		default:
			out.members[i].value = m.mutate(out.members[i].value)
		}
		return out
	case string:
		if m.Intn(2) == 0 {
			for range 20 { // another string, so that types and roles vary
				if s, ok := pick().(string); ok {
					return s
				}
			}
		}
	}
	return pick()
}

// The two implementations agree on random changes to the vectors.
func TestReferenceAgrees(t *testing.T) {
	ask := reference(t)
	key, vs := loadVectors(t)
	m := newMutator(vs, 1)
	// What makes a body not covered. No vector mutated has them.
	for _, body := range []string{`{"type":"item_reference"}`, `{"type":"reasoning"}`, `{"previous_response_id":"a"}`, `{"cached_content":"a"}`, `{"audio":{}}`,
		`{"type":"image_generation_call","id":"a"}`, `{"name":"` + strings.Repeat("é", 128) + `"}`, `{"name":"a\u0000"}`} {
		o := parseJSON([]byte(body)).(*object)
		m.keys, m.values = append(m.keys, o.members[0].key), append(m.values, o, o.members[0].value)
	}
	vs = mutable(vs)
	const rounds = 4000
	covered := 0
	for i := range rounds {
		v := vs[i%len(vs)]
		body := parseJSON([]byte(v.Body))
		for range 1 + m.Intn(4) {
			body = m.mutate(body)
		}
		raw := appendJSON(nil, body, true)
		got := describe(t, key, v.Format, raw, v.Response)
		if !assert.Equal(t, normal(ask(t, v.Format, raw, v.Response)), normal(got), "%s %s", v.Format, raw) {
			return
		}
		if !got.NotCovered {
			covered++
		}
	}
	assert.Greater(t, covered, rounds/3, "most changes must leave a body that is read")
}

// FuzzReference compares the two on any body:
//
//	go test ./pkg/contextledger -run '^$' -fuzz FuzzReference
func FuzzReference(f *testing.F) {
	key, vs := loadVectors(f)
	formats := []string{FormatAnthropic, FormatOpenAI, FormatOpenAIResponses, FormatGoogleAI}
	for _, v := range vs {
		f.Add(uint8(slices.Index(formats, v.Format)), v.Response, []byte(v.Body))
	}
	ask := reference(f)
	f.Fuzz(func(t *testing.T, format uint8, response bool, body []byte) {
		name := formats[int(format)%len(formats)]
		assert.Equal(t, normal(ask(t, name, body, response)), normal(describe(t, key, name, body, response)))
	})
}
