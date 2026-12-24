package emit

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// ListMerge says how an agent reads a list of its settings, and so which
// changes to the list change what the agent does.
type ListMerge string

const (
	// Ordered is a list that only means something as a whole, such as the
	// arguments of a command. A list that Document.Lists leaves out is read
	// like this too.
	Ordered ListMerge = "ordered"
	// Union is a list whose entries all apply, in any order and however often
	// they are there.
	Union ListMerge = "union"
	// LastWins is a list of rules of which the last one that matches decides.
	LastWins ListMerge = "last_wins"
)

// ChangeKind classifies a Change.
type ChangeKind string

const (
	Added   ChangeKind = "added"
	Removed ChangeKind = "removed"
	Changed ChangeKind = "changed"
	// Reordered: the rules of a LastWins list are the same, and a different
	// one can decide.
	Reordered ChangeKind = "reordered"
)

// Change is a difference between two results that the agent can notice.
type Change struct {
	Kind ChangeKind `json:"kind"`
	File string     `json:"file"`
	// Path are the keys that lead to the setting.
	Path []string `json:"path"`
	// List says how the agent reads the list that Old and New are entries of.
	// It is empty when they are the setting itself.
	List ListMerge `json:"list,omitempty"`
	// Position is where New is among the rules of a LastWins list, from 1.
	// The rules after it can overrule it.
	Position int `json:"position,omitempty"`
	// Old and New are decoded JSON. For Reordered, they are the rules that
	// both have, in their order.
	Old any `json:"old,omitempty"`
	New any `json:"new,omitempty"`
}

// Diff lists what changes for the agent from old to new; nil is no settings
// at all. A file that says the same as an earlier one, for another platform,
// is left out.
func Diff(old, new *Result) []Change {
	was, is := distinct(old), distinct(new)
	names := map[string]bool{}
	for name := range was {
		names[name] = true
	}
	for name := range is {
		names[name] = true
	}
	changes := []Change{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		d := differ{file: name, lists: is[name].lists}
		if d.lists == nil {
			d.lists = was[name].lists
		}
		d.object(nil, was[name].settings, is[name].settings)
		changes = append(changes, d.changes...)
	}
	return changes
}

// distinct returns the files of r by name, without those that repeat the
// settings of an earlier one.
func distinct(r *Result) map[string]File {
	out := map[string]File{}
	if r == nil {
		return out
	}
	for i, f := range r.Files {
		if !slices.ContainsFunc(r.Files[:i], func(o File) bool { return reflect.DeepEqual(o.settings, f.settings) }) {
			out[f.Name] = f
		}
	}
	return out
}

type differ struct {
	file    string
	lists   map[string]ListMerge
	changes []Change
}

func (d *differ) add(c Change) {
	c.File = d.file
	c.Path = slices.Clone(c.Path)
	d.changes = append(d.changes, c)
}

func (d *differ) object(path []string, old, new map[string]any) {
	keys := map[string]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range new {
		keys[k] = true
	}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		was, had := old[k]
		is, has := new[k]
		d.value(append(slices.Clone(path), k), was, is, had, has)
	}
}

func (d *differ) value(path []string, old, new any, had, has bool) {
	if had && has && reflect.DeepEqual(old, new) {
		return
	}
	wasObject, oldIs := old.(map[string]any)
	isObject, newIs := new.(map[string]any)
	// An object that comes or goes is reported by what is in it. One without
	// anything in it is a value.
	if (oldIs || !had) && (newIs || !has) && len(wasObject)+len(isObject) > 0 {
		d.object(path, wasObject, isObject)
		return
	}
	wasList, oldIs := old.([]any)
	isList, newIs := new.([]any)
	// The same for a list, except that an empty one can mean something else
	// than none: "allow nothing".
	if merge := listMerge(d.lists, path); (merge == Union || merge == LastWins) && oldIs && newIs {
		d.list(path, merge, wasList, isList)
		return
	}
	switch {
	case !had:
		d.add(Change{Kind: Added, Path: path, New: new})
	case !has:
		d.add(Change{Kind: Removed, Path: path, Old: old})
	default:
		d.add(Change{Kind: Changed, Path: path, Old: old, New: new})
	}
}

// entry is an entry of a list, with its canonical JSON to compare it by.
type entry struct {
	key      string
	value    any
	position int
}

// entries returns the entries that count: of equal ones, the last, which is
// the one that decides in a LastWins list.
func entries(list []any) []entry {
	seen := map[string]bool{}
	var out []entry
	for i, v := range slices.Backward(list) {
		raw, err := json.Marshal(v)
		if err != nil { // decoded JSON
			panic(fmt.Sprintf("emit: %v", err))
		}
		if !seen[string(raw)] {
			seen[string(raw)] = true
			out = append(out, entry{string(raw), v, i + 1})
		}
	}
	slices.Reverse(out)
	return out
}

func (d *differ) list(path []string, merge ListMerge, old, new []any) {
	was, is := entries(old), entries(new)
	// split returns the entries of list that other has too, and adds a change
	// for each of the rest.
	split := func(list, other []entry, change func(entry) Change) (keys []string, values []any) {
		in := map[string]bool{}
		for _, e := range other {
			in[e.key] = true
		}
		for _, e := range list {
			if in[e.key] {
				keys, values = append(keys, e.key), append(values, e.value)
				continue
			}
			c := change(e)
			c.Path, c.List = path, merge
			d.add(c)
		}
		return keys, values
	}
	oldKeys, oldValues := split(was, is, func(e entry) Change { return Change{Kind: Removed, Old: e.value} })
	newKeys, newValues := split(is, was, func(e entry) Change {
		c := Change{Kind: Added, New: e.value}
		if merge == LastWins {
			c.Position = e.position
		}
		return c
	})
	if merge == LastWins && !slices.Equal(oldKeys, newKeys) {
		d.add(Change{Kind: Reordered, Path: path, List: merge, Old: oldValues, New: newValues})
	}
}

// listMerge looks path up in lists, whose keys are paths with dots in between
// and "*" for any one key. It is "" for a list that is not there.
func listMerge(lists map[string]ListMerge, path []string) ListMerge {
	for pattern, merge := range lists {
		keys := strings.Split(pattern, ".")
		if slices.EqualFunc(keys, path, func(k, p string) bool { return k == "*" || k == p }) {
			return merge
		}
	}
	return ""
}

// UndeclaredLists returns the lists in the settings of r that their
// document's Lists leaves out, for the tests of the emitters.
func UndeclaredLists(r *Result) []string {
	var out []string
	for _, f := range r.Files {
		var walk func(path []string, settings map[string]any)
		walk = func(path []string, settings map[string]any) {
			for _, k := range slices.Sorted(maps.Keys(settings)) {
				p := append(slices.Clone(path), k)
				switch v := settings[k].(type) {
				case map[string]any:
					walk(p, v)
				case []any:
					if listMerge(f.lists, p) == "" {
						out = append(out, f.Name+": "+strings.Join(p, "."))
					}
				}
			}
		}
		walk(nil, f.settings)
	}
	return out
}
