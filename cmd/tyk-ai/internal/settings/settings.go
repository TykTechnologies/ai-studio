// Package settings adds settings to a user's own settings file, in JSON or
// TOML, and takes out again what it added earlier. Everything else in the file
// stays, and in TOML its comments and layout too.
package settings

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// Table is a table or object of a settings file. Its values are Tables, []any
// and what the format has besides.
type Table = map[string]any

// Format is how a settings file is written.
type Format struct {
	parse func(data []byte) (Table, error)
	// edit returns data with the contents want.
	edit func(data []byte, have, want Table) ([]byte, error)
	// fromJSON prepares what was decoded from JSON.
	fromJSON func(v any) any
	// whole reports whether the value at path is one definition: it replaces
	// what the user has there.
	whole func(path []string) bool
}

// ErrNotParsed: the user's file is not valid.
var ErrNotParsed = errors.New("the file cannot be read as settings")

// Update returns data, a user's settings file, with the settings ours in it,
// and what of ours was not there before: the next call takes that as added. Of
// ours, a list adds to the user's list, and any other value replaces theirs.
// If nothing is to be changed, out is data.
func (f Format) Update(data, ours []byte, added Table) (out []byte, addedNow Table, err error) {
	have, err := f.parse(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrNotParsed, err)
	}
	set, err := f.parse(ours)
	if err != nil {
		return nil, nil, err
	}
	added, _ = f.fromJSON(added).(Table)
	_, addedNow = f.merge(subtract(have, added), set, nil)
	// Only what is not in ours any more is taken out, so that the rest stays
	// where it is.
	want, _ := f.merge(subtract(have, subtract(added, set)), set, nil)
	if equal(have, want) {
		return data, addedNow, nil
	}
	if out, err = f.edit(data, have, want); err != nil {
		return nil, nil, err
	}
	// The user's file is not the place to find out that an edit went wrong.
	if got, err := f.parse(out); err != nil || !equal(got, want) {
		return nil, nil, errors.New("the settings cannot be added to the file without changing others in it")
	}
	return out, addedNow, nil
}

// merge returns base with set in it, and what of set was not in base.
func (f Format) merge(base, set Table, path []string) (out, added Table) {
	out, added = Table{}, Table{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range set {
		at := append(slices.Clone(path), k)
		old, ok := base[k]
		oldTable, isTable := old.(Table)
		vTable, toTable := v.(Table)
		oldList, isList := old.([]any)
		vList, toList := v.([]any)
		switch {
		case ok && equal(old, v):
		case isTable && toTable && !f.whole(at):
			merged, a := f.merge(oldTable, vTable, at)
			out[k] = merged
			if len(a) > 0 {
				added[k] = a
			}
		case isList && toList && !ordered(at):
			list, a := slices.Clone(oldList), []any{}
			for _, e := range vList {
				if !contains(list, e) {
					list, a = append(list, e), append(a, e)
				}
			}
			out[k] = list
			if len(a) > 0 {
				added[k] = a
			}
		default:
			out[k], added[k] = v, v
		}
	}
	return out, added
}

// subtract returns base without what was added, as far as it is unchanged.
func subtract(base, added Table) Table {
	out := Table{}
	for k, v := range base {
		a, ok := added[k]
		vTable, isTable := v.(Table)
		aTable, wasTable := a.(Table)
		vList, isList := v.([]any)
		aList, wasList := a.([]any)
		switch {
		case !ok:
			out[k] = v
		case equal(v, a):
		case isTable && wasTable:
			if rest := subtract(vTable, aTable); len(rest) > 0 {
				out[k] = rest
			}
		case isList && wasList && !ordered([]string{k}):
			rest := slices.DeleteFunc(slices.Clone(vList), func(e any) bool { return contains(aList, e) })
			if len(rest) > 0 {
				out[k] = rest
			}
		default:
			out[k] = v
		}
	}
	return out
}

// ordered reports whether the list at path is one value, such as a command's
// arguments. The agents join their other lists.
func ordered(path []string) bool { return path[len(path)-1] == "args" }

func contains(list []any, v any) bool {
	return slices.ContainsFunc(list, func(e any) bool { return equal(e, v) })
}

// equal compares two values; an empty table is as good as none.
func equal(a, b any) bool { return reflect.DeepEqual(normal(a), normal(b)) }

func normal(v any) any {
	switch v := v.(type) {
	case Table:
		out := Table{}
		for k, e := range v {
			n := normal(e)
			if t, ok := n.(Table); ok && len(t) == 0 {
				continue
			}
			out[k] = n
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = normal(e)
		}
		return out
	}
	return v
}

// key makes a path a map key.
func key(path []string) string { return strings.Join(path, "\x00") }
