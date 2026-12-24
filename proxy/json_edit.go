package proxy

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
)

// encodeEdited encodes obj, which was decoded from body (decodeNativeObject) and
// then changed. Only what changed is written anew, every other byte is body's:
// OpenAI's prompt cache misses when the keys of a tool's schema change places.
// A body that can't be edited so, such as one that repeats a key, is encoded
// from obj alone.
func encodeEdited(body []byte, obj map[string]any) ([]byte, error) {
	if was, err := decodeNativeObject(body); err == nil && segments.CheckKeys(body) == nil {
		var d jsonDiff
		if d.compare(was, obj, 0) {
			if out, err := segments.Apply(body, d.edits); err == nil {
				return out, nil
			}
		}
	}
	return json.Marshal(obj)
}

// maxEditSteps bounds what segments.Apply takes to find the values to edit: the
// bytes of their paths and the members of the objects on them.
const maxEditSteps = 4 << 20

// jsonDiff collects the edits that make one JSON value of another.
type jsonDiff struct {
	edits []segments.Edit
	path  []string // to the values compared now
	steps int      // of all edits
}

var pointerEscapes = strings.NewReplacer("~", "~0", "/", "~1")

// compare adds the edits that make now of was. steps are those to get here. It
// returns false when the edits take too many steps or can't be encoded.
func (d *jsonDiff) compare(was, now any, steps int) bool {
	switch now := now.(type) {
	case map[string]any:
		if was, ok := was.(map[string]any); ok && sameKeys(was, now) {
			for k, v := range now {
				if !d.member(k, was[k], v, steps+len(now)+len(k)) {
					return false
				}
			}
			return true
		}
	case []any:
		if was, ok := was.([]any); ok && len(was) == len(now) {
			for i, v := range now {
				if !d.member(strconv.Itoa(i), was[i], v, steps+1) {
					return false
				}
			}
			return true
		}
	case string, json.Number, bool, nil:
		switch was.(type) {
		case string, json.Number, bool, nil:
			if was == now {
				return true
			}
		}
	}
	if d.steps += steps; d.steps > maxEditSteps {
		return false
	}
	var path strings.Builder
	for _, name := range d.path {
		path.WriteByte('/')
		_, _ = pointerEscapes.WriteString(&path, name)
	}
	value, err := segments.EncodeJSON(now)
	d.edits = append(d.edits, segments.Edit{Path: path.String(), Value: []byte(value)})
	return err == nil
}

func (d *jsonDiff) member(name string, was, now any, steps int) bool {
	d.path = append(d.path, name)
	defer func() { d.path = d.path[:len(d.path)-1] }()
	return d.compare(was, now, steps)
}

func sameKeys(a, b map[string]any) bool {
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return len(a) == len(b)
}
