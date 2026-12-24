package settings

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// TOML returns the format of a TOML file. whole says which tables are one
// definition each.
func TOML(whole func(path []string) bool) Format {
	return Format{parse: parseTOML, edit: editTOML, fromJSON: tomlFromJSON, whole: whole}
}

func parseTOML(data []byte) (Table, error) {
	t := Table{}
	err := toml.Unmarshal(bytes.TrimPrefix(data, bom), &t)
	return t, err
}

// tomlFromJSON gives numbers the types parseTOML does.
func tomlFromJSON(v any) any {
	switch v := v.(type) {
	case Table:
		out := make(Table, len(v))
		for k, e := range v {
			out[k] = tomlFromJSON(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = tomlFromJSON(e)
		}
		return out
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	}
	return v
}

// statement is a table header or a key with its value, in the lines [start,
// end) of the file.
type statement struct {
	start, end int
	// path is where it is. An element of an array of tables is its index
	// there: "hooks", "Stop", "#0".
	path   []string
	header bool
}

func index(i int) string { return "#" + strconv.Itoa(i) }

// statements returns the statements in data, which is valid.
func statements(data []byte) ([]statement, error) {
	p := unstable.Parser{KeepComments: true}
	p.Reset(data)
	var (
		out    []statement
		table  []string
		counts = map[string]int{} // of the elements of an array of tables
	)
	open := false // the last of out has no end yet
	for p.NextExpression() {
		e := p.Expression()
		var at int
		if e.Kind == unstable.Comment {
			at = int(e.Raw.Offset)
		} else {
			it := e.Key()
			it.Next()
			at = int(it.Node().Raw.Offset)
		}
		start := bytes.LastIndexByte(data[:at], '\n') + 1
		if e.Kind == unstable.Comment && len(bytes.TrimSpace(data[start:at])) > 0 {
			continue // behind a statement
		}
		if open {
			last := &out[len(out)-1]
			last.end = last.start + len(bytes.TrimRight(data[last.start:start], " \t\r\n"))
		}
		if open = e.Kind != unstable.Comment; !open {
			continue
		}
		var path []string
		if e.Kind == unstable.KeyValue {
			path = slices.Clone(table)
		}
		for it := e.Key(); it.Next(); {
			path = append(path, string(it.Node().Data))
			if e.Kind == unstable.KeyValue {
				continue
			}
			n := counts[key(path)]
			if e.Kind == unstable.ArrayTable && it.IsLast() {
				n++
				counts[key(path)] = n
			}
			if n > 0 {
				path = append(path, index(n-1))
			}
		}
		if e.Kind != unstable.KeyValue {
			table = path
		}
		out = append(out, statement{start: start, path: path, header: e.Kind != unstable.KeyValue})
	}
	if err := p.Error(); err != nil {
		return nil, err
	}
	if open {
		last := &out[len(out)-1]
		last.end = last.start + len(bytes.TrimRight(data[last.start:], " \t\r\n"))
	}
	for i := range out { // the line break too
		if n := bytes.IndexByte(data[out[i].end:], '\n'); n >= 0 {
			out[i].end += n + 1
		} else {
			out[i].end = len(data)
		}
	}
	return out, nil
}

// difference returns the paths in have that go, and what is new in want.
func difference(have, want Table, path []string) (gone [][]string, added Table) {
	added = Table{}
	for k, v := range have {
		at := append(slices.Clone(path), k)
		w, ok := want[k]
		vTable, isTable := v.(Table)
		wTable, toTable := w.(Table)
		vList, isTables := tables(v)
		wList, toTables := tables(w)
		switch {
		case !ok:
			gone = append(gone, at)
		case equal(v, w):
		case isTable && toTable:
			g, a := difference(vTable, wTable, at)
			gone = append(gone, g...)
			if len(a) > 0 {
				added[k] = a
			}
		case isTables && toTables:
			// What stays has kept its order, and new elements follow.
			kept := 0
			for i, e := range vList {
				if kept < len(wList) && equal(e, wList[kept]) {
					kept++
				} else {
					gone = append(gone, append(slices.Clone(at), index(i)))
				}
			}
			if kept < len(wList) {
				added[k] = wList[kept:]
			}
		default:
			gone = append(gone, at)
			added[k] = w
		}
	}
	for k, w := range want {
		if _, ok := have[k]; !ok {
			added[k] = w
		}
	}
	return gone, added
}

// tables returns v as the elements of an array of tables, if it can be one.
func tables(v any) ([]any, bool) {
	list, ok := v.([]any)
	return list, ok && len(list) > 0 && !slices.ContainsFunc(list, func(e any) bool { _, ok := e.(Table); return !ok })
}

// editTOML changes only the lines it has to. It does not know every way to
// write TOML: Update checks the result.
func editTOML(data []byte, have, want Table) ([]byte, error) {
	data = bytes.TrimPrefix(data, bom)
	list, err := statements(data)
	if err != nil {
		return nil, err
	}
	gone, added := difference(have, want, nil)
	e := tomlEditor{headers: map[string]int{}, insert: map[int]string{}}
	var cuts [][2]int
	top, inTable := 0, false // top is the end of the keys before any table
	for _, s := range list {
		if inTable = inTable || s.header; !inTable {
			top = s.end
		}
		if slices.ContainsFunc(gone, func(g []string) bool { return len(g) <= len(s.path) && slices.Equal(g, s.path[:len(g)]) }) {
			cuts = append(cuts, [2]int{s.start, s.end})
			continue
		}
		if s.header {
			e.headers[key(s.path)] = s.end
		}
	}
	e.headers[""] = top
	if err := e.add(added, nil); err != nil {
		return nil, err
	}

	// Put it together: the file without the cuts, with the insertions.
	type insertion struct {
		at   int
		text string
	}
	var ins []insertion
	for at, text := range e.insert {
		ins = append(ins, insertion{at, text})
	}
	slices.SortFunc(ins, func(a, b insertion) int { return cmp.Compare(a.at, b.at) })
	var out bytes.Buffer
	pos := 0
	copyTo := func(end int) {
		for len(cuts) > 0 && cuts[0][0] < end {
			out.Write(data[pos:max(pos, cuts[0][0])])
			pos = max(pos, cuts[0][1])
			cuts = cuts[1:]
		}
		if pos < end {
			out.Write(data[pos:end])
			pos = end
		}
	}
	line := func() { // starts a new line
		if b := out.Bytes(); len(b) > 0 && b[len(b)-1] != '\n' {
			out.WriteByte('\n')
		}
	}
	for _, i := range ins {
		copyTo(i.at)
		line()
		out.WriteString(i.text)
	}
	copyTo(len(data))
	if e.tail.Len() > 0 {
		line()
		tail := e.tail.String()
		if out.Len() == 0 {
			tail = strings.TrimPrefix(tail, "\n")
		}
		out.WriteString(tail)
	}
	if bytes.Contains(data, []byte("\r\n")) {
		return bytes.ReplaceAll(bytes.ReplaceAll(out.Bytes(), []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n")), nil
	}
	return out.Bytes(), nil
}

type tomlEditor struct {
	// headers is where the first line below each table's header is.
	headers map[string]int
	insert  map[int]string
	tail    bytes.Buffer
}

// split returns t's own keys, and those that get headers of their own.
func split(t Table) (own, nested Table) {
	own, nested = Table{}, Table{}
	for k, v := range t {
		_, isTable := v.(Table)
		if _, isTables := tables(v); isTable || isTables {
			nested[k] = v
		} else {
			own[k] = v
		}
	}
	return own, nested
}

// add writes the new contents of the table at path: below its header if it has
// one, else as a table at the end.
func (e *tomlEditor) add(t Table, path []string) error {
	own, nested := split(t)
	if len(own) > 0 || len(nested) == 0 {
		text, err := toml.Marshal(own)
		if err != nil {
			return err
		}
		if at, ok := e.headers[key(path)]; ok {
			e.insert[at] += string(text)
		} else {
			if err := e.header("[", path, "]"); err != nil {
				return err
			}
			e.tail.Write(text)
		}
	}
	return e.nested(nested, path)
}

func (e *tomlEditor) nested(t Table, path []string) error {
	for _, k := range slices.Sorted(maps.Keys(t)) {
		at := append(slices.Clone(path), k)
		if sub, ok := t[k].(Table); ok {
			if err := e.add(sub, at); err != nil {
				return err
			}
			continue
		}
		for _, elem := range t[k].([]any) {
			if err := e.header("[[", at, "]]"); err != nil {
				return err
			}
			own, nested := split(elem.(Table))
			text, err := toml.Marshal(own)
			if err != nil {
				return err
			}
			e.tail.Write(text)
			if err := e.nested(nested, at); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *tomlEditor) header(open string, path []string, end string) error {
	parts := make([]string, len(path))
	for i, k := range path {
		b, err := toml.Marshal(Table{k: 0})
		if err != nil {
			return err
		}
		parts[i] = strings.TrimSuffix(strings.TrimSpace(string(b)), " = 0")
	}
	e.tail.WriteString("\n" + open + strings.Join(parts, ".") + end + "\n")
	return nil
}
