package emit

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// Format is how a document is written.
type Format string

const (
	// JSON is indented JSON, for a file.
	JSON Format = ""
	// JSONLine is JSON on one line, for a registry value or a response.
	JSONLine Format = "json_line"
	// Plist is an XML property list, for macOS managed preferences.
	Plist Format = "plist"
	// TOML is TOML with sorted keys.
	TOML Format = "toml"
	// LauncherSh and LauncherPS1 are scripts that start an agent whose gateway
	// is in environment variables (Launcher).
	LauncherSh  Format = "launcher_sh"
	LauncherPS1 Format = "launcher_ps1"
)

// Encode writes decoded JSON.
func (f Format) Encode(settings map[string]any) ([]byte, error) {
	switch f {
	case JSON:
		return encodeJSON(settings, "  ")
	case JSONLine:
		b, err := encodeJSON(settings, "")
		return bytes.TrimSuffix(b, []byte("\n")), err
	case TOML:
		return encodeTOML(settings)
	case LauncherSh, LauncherPS1:
		return encodeLauncher(f, settings)
	case Plist:
		var b strings.Builder
		b.WriteString(xml.Header)
		b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
		b.WriteString("<plist version=\"1.0\">\n")
		if err := writePlist(&b, settings, ""); err != nil {
			return nil, err
		}
		b.WriteString("</plist>\n")
		return []byte(b.String()), nil
	}
	return nil, fmt.Errorf("unknown format %q", f)
}

func encodeJSON(v any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	err := enc.Encode(v)
	return buf.Bytes(), err
}

// writePlist writes decoded JSON. A property list has no null.
func writePlist(b *strings.Builder, v any, indent string) error {
	element := func(name, text string) {
		b.WriteString(indent + "<" + name + ">")
		_ = xml.EscapeText(b, []byte(text)) // a Builder never fails
		b.WriteString("</" + name + ">\n")
	}
	switch v := v.(type) {
	case map[string]any:
		b.WriteString(indent + "<dict>\n")
		for _, k := range slices.Sorted(maps.Keys(v)) {
			b.WriteString(indent + "  <key>")
			_ = xml.EscapeText(b, []byte(k))
			b.WriteString("</key>\n")
			if err := writePlist(b, v[k], indent+"  "); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
		b.WriteString(indent + "</dict>\n")
	case []any:
		b.WriteString(indent + "<array>\n")
		for _, e := range v {
			if err := writePlist(b, e, indent+"  "); err != nil {
				return err
			}
		}
		b.WriteString(indent + "</array>\n")
	case string:
		element("string", v)
	case bool:
		fmt.Fprintf(b, "%s<%t/>\n", indent, v)
	case float64:
		if v != math.Trunc(v) {
			element("real", fmt.Sprint(v))
		} else {
			element("integer", fmt.Sprintf("%.0f", v))
		}
	default:
		return fmt.Errorf("a property list cannot hold %v", v)
	}
	return nil
}
