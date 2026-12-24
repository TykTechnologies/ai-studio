package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
)

// JSON is a file with one JSON object. Its keys keep their order.
var JSON = Format{
	parse: func(data []byte) (Table, error) {
		t, _, err := parseJSON(data)
		return t, err
	},
	edit:     editJSON,
	fromJSON: func(v any) any { return v },
	whole:    func([]string) bool { return false },
}

var bom = []byte("\ufeff")

// parseJSON returns the object in data, and the order of the keys of each
// object in it by the object's path. A file without content is an empty object.
func parseJSON(data []byte) (Table, map[string][]string, error) {
	data = bytes.TrimPrefix(data, bom)
	order := map[string][]string{}
	if len(bytes.TrimSpace(data)) == 0 {
		return Table{}, order, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeJSON(dec, nil, order)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, nil, fmt.Errorf("near byte %d: %w", dec.InputOffset(), err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("there is more after the JSON object")
	}
	t, ok := v.(Table)
	if !ok {
		return nil, nil, errors.New("it is not a JSON object")
	}
	return t, order, nil
}

func decodeJSON(dec *json.Decoder, path []string, order map[string][]string) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		t, keys := Table{}, []string{}
		for dec.More() {
			name, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k := name.(string)
			if _, twice := t[k]; twice {
				return nil, fmt.Errorf("the key %q is there twice", k)
			}
			if t[k], err = decodeJSON(dec, append(slices.Clone(path), k), order); err != nil {
				return nil, err
			}
			keys = append(keys, k)
		}
		order[key(path)] = keys
		_, err := dec.Token()
		return t, err
	case json.Delim('['):
		list := []any{}
		for dec.More() {
			e, err := decodeJSON(dec, append(slices.Clone(path), strconv.Itoa(len(list))), order)
			if err != nil {
				return nil, err
			}
			list = append(list, e)
		}
		_, err := dec.Token()
		return list, err
	}
	return tok, nil
}

func editJSON(data []byte, _, want Table) ([]byte, error) {
	_, order, err := parseJSON(data)
	if err != nil {
		return nil, err
	}
	var compact, out bytes.Buffer
	if err := encodeJSON(&compact, want, nil, order); err != nil {
		return nil, err
	}
	if err := json.Indent(&out, compact.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// encodeJSON writes v with its keys in the order given, and new ones sorted
// after them.
func encodeJSON(b *bytes.Buffer, v any, path []string, order map[string][]string) error {
	switch v := v.(type) {
	case Table:
		old := order[key(path)]
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		rank := func(k string) int {
			if i := slices.Index(old, k); i >= 0 {
				return i
			}
			return len(old)
		}
		slices.SortStableFunc(keys, func(x, y string) int { return rank(x) - rank(y) })
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encodeJSON(b, k, nil, nil); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := encodeJSON(b, v[k], append(slices.Clone(path), k), order); err != nil {
				return err
			}
		}
		b.WriteByte('}')
		return nil
	case []any:
		b.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encodeJSON(b, e, append(slices.Clone(path), strconv.Itoa(i)), order); err != nil {
				return err
			}
		}
		b.WriteByte(']')
		return nil
	}
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// ParseAdded reads the JSON of what Update returned as added.
func ParseAdded(data []byte) (Table, error) {
	t, _, err := parseJSON(data)
	return t, err
}
