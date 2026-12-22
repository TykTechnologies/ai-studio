package compress

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/pkg/promptcompress/config"
)

// Some loops are one pass here and nested in the plugin (compress.go). The
// first tests hold them to one pass, by counting steps or allocations. The
// others hold them to the plugin's results: plugin* are its loops as they are.

func pick(r *rand.Rand, n int, parts ...string) string {
	var b strings.Builder
	for range n {
		b.WriteString(parts[r.Intn(len(parts))])
	}
	return b.String()
}

func TestStripANSIIsOnePass(t *testing.T) {
	const n = 20000
	for name, s := range map[string]string{
		"no end":        strings.Repeat("\x1b]", n),
		"ends before":   "\x1b]0;a\x07" + strings.Repeat("\x1b]", n),
		"ends after":    strings.Repeat("\x1b]", n) + "\x07",
		"each ends":     strings.Repeat("\x1b]0;a\x1b\\", n),
		"escape at end": strings.Repeat("\x1b]", n) + "\x1b",
	} {
		steps := &loopSteps{}
		stripANSISteps(s, steps)
		assert.LessOrEqual(t, steps.n, len(s), name)
	}
}

func TestDropFarContextIsOnePass(t *testing.T) {
	const n = 20000
	var first, second, even, odd []int
	for i := range n {
		first, second = append(first, i), append(second, n+i)
		even, odd = append(even, 2*i), append(odd, 2*i+1)
	}
	for name, c := range map[string]struct{ context, changes []int }{
		"changes first": {second, first}, "context first": {first, second}, "mixed": {even, odd},
	} {
		steps := &loopSteps{}
		dropFarContext(make([]bool, 2*n), c.context, c.changes, steps)
		assert.LessOrEqual(t, steps.n, len(c.context)+len(c.changes), name)
	}
}

func TestListingDoesNotCopyParentNames(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation bounds need a build without -race")
	}
	text := "├── " + strings.Repeat("a", 50000) + "\n" + strings.Repeat("│   ├── b\n", 5000)
	lines := strings.Split(text, "\n")
	require.True(t, listingReducer.detect(lines))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	listingReducer.plan(lines)
	runtime.ReadMemStats(&after)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(20*len(text)))
}

func pluginStripANSI(s string) string {
	if strings.IndexByte(s, 0x1b) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c != 0x1b || i+1 >= len(s) {
			b.WriteByte(c)
			i++
			continue
		}
		switch s[i+1] {
		case '[':
			j := i + 2
			// Parameter and intermediate bytes, then one final byte.
			for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
				j++
			}
			if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
				i = j + 1
				continue
			}
			// Not a complete sequence: keep it as text.
			b.WriteByte(c)
			i++
		case ']':
			j := i + 2
			end := -1
			for ; j < len(s); j++ {
				if s[j] == 0x07 {
					end = j + 1
					break
				}
				if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
					end = j + 2
					break
				}
			}
			if end < 0 {
				b.WriteByte(c)
				i++
				continue
			}
			i = end
		default:
			// ESC, any intermediate bytes, then a final byte: ESC c, ESC M,
			// ESC ( B and the like.
			j := i + 1
			for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
				j++
			}
			if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
				i = j + 1
				continue
			}
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

func TestStripANSIMatchesPlugin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	stripped := 0
	for range 20000 {
		s := pick(r, r.Intn(12), "\x1b]", "\x07", "\x1b]\\", "\x1b", "\\", "a", "é", "]", "\n", "[", "3", "(")
		want := pluginStripANSI(s)
		require.Equal(t, want, stripANSI(s), "%q", s)
		if want != s {
			stripped++
		}
	}
	assert.Greater(t, stripped, 1000)
}

func TestDropFarContextMatchesPlugin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for range 5000 {
		n := r.Intn(40)
		var context, changes []int
		want, got := make([]bool, n), make([]bool, n)
		for i := range n {
			switch r.Intn(8) {
			case 0:
				changes = append(changes, i)
			case 1:
				want[i], got[i] = true, true // dropped already
				context = append(context, i)
			case 2:
			default:
				context = append(context, i)
			}
		}
		for _, c := range context {
			near := false
			for _, ch := range changes {
				if d := c - ch; d <= diffContext && d >= -diffContext {
					near = true
				}
			}
			want[c] = want[c] || !near
		}
		dropFarContext(got, context, changes, nil)
		require.Equal(t, want, got, "context %v changes %v", context, changes)
	}
}

func pluginListing(lines []string) []bool {
	drop := make([]bool, len(lines))
	perDir := map[string]int{}
	var treePath []string
	for i, l := range lines {
		var dir string
		depth := 0
		switch {
		case listLong.MatchString(l):
			dir = "."
		case listTree.MatchString(l):
			m := listTree.FindStringSubmatch(l)
			depth = len([]rune(m[1]))/4 + 1
			name := strings.TrimPrefix(l, m[0])
			if depth > len(treePath) {
				treePath = append(treePath, make([]string, depth-len(treePath))...)
			}
			treePath = append(treePath[:depth-1], name)
			dir = strings.Join(treePath[:depth-1], "/")
			if listNoise.MatchString("/" + dir + "/") {
				drop[i] = true
				continue
			}
		case listFind.MatchString(l) && strings.Contains(l, "/"):
			p := strings.TrimPrefix(l, "./")
			depth = strings.Count(p, "/") + 1
			dir = p[:max(strings.LastIndexByte(p, '/'), 0)]
			if listNoise.MatchString("/" + dir + "/") {
				drop[i] = true
				continue
			}
		default:
			continue
		}
		perDir[dir]++
		drop[i] = depth > listDepth || perDir[dir] > listPerDir
	}
	return drop
}

// Few names, so paths repeat, across the three kinds of line, and
// directories pass listPerDir.
func TestListingMatchesPlugin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	names := []string{"a", "a", "b", ".", "", "a/b", "/", "vendor", "x/dist", "dist/x"}
	for range 60 {
		lines := make([]string, 400)
		for i := range lines {
			switch r.Intn(8) {
			case 0:
				lines[i] = "-rw-r--r-- 1 a"
			case 1, 2:
				lines[i] = "./" + pick(r, r.Intn(4), "a/", "b/", "./", "/", "vendor/") + "f"
			case 3:
				lines[i] = pick(r, 1, "", "other text", "/")
			default:
				lines[i] = pick(r, r.Intn(4)*r.Intn(3), "│   ", "    ") + "├── " + pick(r, 1, names...)
			}
		}
		require.Equal(t, pluginListing(lines), listingReducer.plan(lines).drop, "%q", lines)
	}
}

func TestMaskBoundaryMatchesPlugin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	moved := 0
	for range 5000 {
		lastTurn := r.Intn(30)
		p := &config.Policy{MaskAfterTurns: r.Intn(12), MaskStepTokens: r.Intn(200)}
		units := make([]segments.Unit, r.Intn(60))
		for i := range units {
			u := &units[i]
			u.Turn, u.Text, u.Leaves = r.Intn(lastTurn+3)-1, strings.Repeat("a", r.Intn(400)), make([]segments.Segment, 1+r.Intn(5)/4)
			if r.Intn(3) > 0 {
				u.Kind, u.Text = guardrails.KindToolResult, strings.Repeat("a", r.Intn(4000))
				u.ServerTool = r.Intn(4) == 0
			}
		}
		want := pluginMaskBoundary(units, lastTurn, p)
		require.Equal(t, want, maskBoundary(units, lastTurn, p))
		if want > 0 {
			moved++
		}
	}
	assert.Greater(t, moved, 300)
}

func pluginMaskBoundary(units []segments.Unit, lastTurn int, p *config.Policy) int {
	eligible := lastTurn - p.MaskAfterTurns + 1
	if p.MaskAfterTurns <= 0 || eligible <= 0 {
		return 0
	}
	maskable, all := make([]int, eligible), make([]int, lastTurn+1)
	for _, u := range units {
		if u.Turn < 0 || u.Turn > lastTurn {
			continue
		}
		n := selectionTokens(u.Text)
		all[u.Turn] += n
		if u.Kind == guardrails.KindToolResult && !u.ServerTool && len(u.Leaves) == 1 && u.Turn < eligible {
			maskable[u.Turn] += n
		}
	}
	boundary, since := 0, 0
	for t := range eligible {
		since += maskable[t]
		if since < max(p.MaskStepTokens, 1) {
			continue
		}
		recache := 0
		for k := t + 1; k <= t+p.MaskAfterTurns && k <= lastTurn; k++ {
			recache += all[k]
		}
		if float64(since) >= maskRecacheRatio*float64(recache) {
			boundary, since = t+1, 0
		}
	}
	return boundary
}

// A dropped tool's cache_control goes to the nearest kept tool before it,
// else after it.
func TestDroppedBreakpointsMoveAsInPlugin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for range 2000 {
		var items []string
		var dropped, has []bool
		for i := range 1 + r.Intn(9) {
			drop, bp := r.Intn(2) == 0, r.Intn(3) == 0
			name, cc := "keep", ""
			if drop {
				name = "drop"
			}
			if bp {
				cc = fmt.Sprintf(`,"cache_control":{"n":%d}`, i)
			}
			items = append(items, fmt.Sprintf(`{"name":"%s%d"%s}`, name, i, cc))
			dropped, has = append(dropped, drop), append(has, bp)
		}
		want := append([]string(nil), items...)
		got := append([]bool(nil), has...)
		for i := range items {
			if !dropped[i] || !has[i] {
				continue
			}
			j := -1
			for k := i - 1; k >= 0 && j < 0; k-- {
				if !dropped[k] {
					j = k
				}
			}
			for k := i + 1; k < len(items) && j < 0; k++ {
				if !dropped[k] {
					j = k
				}
			}
			if j >= 0 && !got[j] {
				want[j], got[j] = strings.TrimSuffix(items[j], "}")+fmt.Sprintf(`,"cache_control":{"n":%d}}`, i), true
			}
		}
		var kept []string
		for i, w := range want {
			if !dropped[i] {
				kept = append(kept, w)
			}
		}
		body := `{"tools":[` + strings.Join(items, ",") + `]}`
		edits, _, _ := dropTools("anthropic", []byte(body), []string{"drop*"})
		if len(kept) == 0 || len(kept) == len(items) {
			require.Empty(t, edits, body)
			continue
		}
		require.Len(t, edits, 1, body)
		require.Equal(t, "["+strings.Join(kept, ",")+"]", string(edits[0].Value), body)
	}
}

// A leaf edit inside a tools array that is replaced is left out; one beside
// it, or in an array whose path only starts the same, stays.
func TestEditsInsideAReplacedArrayAreLeftOut(t *testing.T) {
	body := `{"tools":[{"functionDeclarations":[{"name":"drop"},{"name":"keep"}]},{"functionDeclarations":[{"name":"keep"}]}],"contents":[]}`
	require.True(t, json.Valid([]byte(body)))
	var in []segments.Edit
	for _, p := range []string{
		"/tools/0/functionDeclarations/1/description", "/tools/0/functionDeclarations", "/tools/0/functionDeclarationsX/1",
		"/tools/1/functionDeclarations/0/description", "/tools/0", "/contents/0/parts/0/text", "",
	} {
		in = append(in, segments.Edit{Path: p})
	}
	p := &config.Policy{DropTools: []string{"drop"}}
	out := New(Options{}).applyDropTools(Input{Format: "google_ai", Body: []byte(body)}, p, in, EstimatorFor("google_ai", ""), &Report{})
	var paths []string
	for _, e := range out {
		paths = append(paths, e.Path)
	}
	assert.Equal(t, []string{
		"/tools/0/functionDeclarations", "/tools/0/functionDeclarationsX/1", "/tools/1/functionDeclarations/0/description", "/tools/0",
		"/contents/0/parts/0/text", "", "/tools/0/functionDeclarations",
	}, paths)
}
