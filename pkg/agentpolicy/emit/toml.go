package emit

import (
	"bytes"
	"fmt"
	"math"

	"github.com/pelletier/go-toml/v2"
)

func encodeTOML(settings map[string]any) ([]byte, error) {
	v, err := tomlValue(settings)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.SetIndentTables(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// tomlValue prepares decoded JSON for TOML, which tells integers from floats
// and has no null.
func tomlValue(v any) (any, error) {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			var err error
			if out[k], err = tomlValue(e); err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			var err error
			if out[i], err = tomlValue(e); err != nil {
				return nil, err
			}
		}
		return out, nil
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1<<53 {
			return int64(v), nil
		}
		return v, nil
	case string, bool:
		return v, nil
	}
	return nil, fmt.Errorf("TOML cannot hold %v", v)
}
