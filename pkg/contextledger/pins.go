package contextledger

import (
	"slices"
	"strings"
	"unicode"

	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
)

// PinVersion is the version of the rules a tool definition's pin is made by
// (Definitions, Key.Pin). They are apart from FPVersion's, so that approved
// definitions outlive a change of those: a fingerprint covers what a harness
// changes from call to call without the model being told anything else.
//
// Not pinned: tools the vendor defines (web_search, bash_20250124) and those of
// MCP servers the vendor calls itself, which the gateway never sees.
const PinVersion = 1

// wireOnly are the members of a definition that tell the vendor how to handle
// it. A pin leaves them out, with the cache markers.
var wireOnly = append([]string{"strict", "eager_input_streaming", "defer_loading"}, markerNames...)

// Definition is a tool's definition as a request has it. It holds content, as
// Block does.
type Definition struct {
	// Server is the MCP server, "" for a tool of none and for one whose name
	// does not tell where the server's name ends. Tool is "" for what a server's
	// namespace says about the server itself.
	Server, Tool string
	Flags        []string // TextFlags of the definition

	body string // canonical JSON
}

// Pin is the hash of d by the rules of PinVersion.
func (k *Key) Pin(d Definition) Hash { return k.hash("td1", []byte(d.body)) }

// Definitions are the tool definitions in the blocks of a request, each once:
// the tool_def blocks, and what a tool search found (tool_search_output). It
// reads no more than limit, counting repeated ones, and none in namespaces
// deeper than maxNamespaces or with a name that is too long to store: a client
// can send a block with any number, nested in any way. It stops with ErrTooLarge
// as ReadRequest does.
func Definitions(blocks []Block, limit int) (out []Definition, err error) {
	defer recoverRefusal(&err)
	type version struct{ server, tool, body string }
	seen := map[version]bool{}
	add := func(namespace string, def *object) {
		limit--
		d, ok := definition(namespace, def)
		if v := (version{d.Server, d.Tool, d.body}); ok && !seen[v] {
			seen[v] = true
			out = append(out, d)
		}
	}
	for _, b := range blocks {
		if limit <= 0 {
			break
		}
		switch {
		case b.Kind == KindToolDef:
			if def, ok := parsed(b.Body).(*object); ok {
				add(strings.TrimSuffix(strings.TrimSuffix(b.Name, nameOf(def)), "/"), def)
			}
		case b.found:
			var walk func(namespace string, depth int, defs any)
			walk = func(namespace string, depth int, defs any) {
				list, _ := defs.([]any)
				for _, v := range list {
					if limit <= 0 {
						return
					}
					if def, ok := v.(*object); ok {
						add(namespace, def)
						if name := nameOf(def); def.get("type") == "namespace" && depth < maxNamespaces && storable(namespace, name) {
							walk(joined(namespace, name), depth+1, def.get("tools"))
						}
					}
				}
			}
			walk("", 0, parsed(b.Body))
		}
	}
	return out, nil
}

// parsed is a block's JSON, nil for none.
func parsed(body string) (v any) {
	defer skipRefusal()
	return parseJSON([]byte(body))
}

// maxNamespaces is how deep namespaces are read. Agents send one level.
const maxNamespaces = 8

// storable reports whether the hub has room for the joined name. It is asked
// before the names are joined.
func storable(namespace, name string) bool {
	size := len(name)
	if namespace != "" {
		size += len(namespace) + len("/")
	}
	return size <= MaxNameBytes && !strings.Contains(namespace, "\x00") && !strings.Contains(name, "\x00")
}

func joined(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

// innerDefinition is the function or custom object of a chat completions tool.
func innerDefinition(def *object) (inner *object, key string) {
	for _, key := range []string{"function", "custom"} {
		if inner, ok := def.get(key).(*object); ok {
			return inner, key
		}
	}
	return nil, ""
}

// nameOf is the name in a definition, "" for none.
func nameOf(def *object) string {
	if inner, _ := innerDefinition(def); inner != nil {
		def = inner
	}
	name, _ := def.get("name").(string)
	return name
}

// definition is a definition's pin, if it has one: the vendor's own tools have
// a type of their own, or no name.
func definition(namespace string, def *object) (d Definition, ok bool) {
	name := nameOf(def)
	if name == "" || !storable(namespace, name) {
		return d, false
	}
	switch def.get("type") {
	case "namespace":
		def = def.without("tools")
		d.Server, d.Tool = serverAndTool(joined(namespace, name), "")
	case nil, "function", "custom":
		d.Server, d.Tool = serverAndTool(namespace, name)
	default:
		return d, false
	}
	def = def.without(wireOnly...)
	if inner, key := innerDefinition(def); inner != nil {
		def = def.with(key, inner.without(wireOnly...))
	}
	d.body = canonical(def)
	d.Flags = TextFlags(d.body)
	return d, true
}

// serverAndTool splits a tool's name in a request into the MCP server's and the
// tool's own, as MCPServer does except for mcp_<server>_<tool> (Gemini CLI):
// with more underscores nothing in a request tells where the server's name ends.
// The tool then keeps the whole name: one split by the other tools of a request
// could be another in the next, and a changed definition would look like a new
// tool.
func serverAndTool(namespace, name string) (server, tool string) {
	if rest, ok := strings.CutPrefix(namespace, "mcp__"); ok { // Codex
		server, group, _ := strings.Cut(rest, "__")
		if server != "" {
			return server, strings.Trim(group+"/"+name, "/")
		}
	}
	if namespace != "" {
		return "", strings.Trim(namespace+"/"+name, "/")
	}
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok { // Claude Code
		server, tool, _ = strings.Cut(rest, "__")
	} else if rest, ok := strings.CutPrefix(name, "mcp_"); ok && strings.Count(rest, "_") == 1 {
		server, tool, _ = strings.Cut(rest, "_")
	} else if !ok { // Goose
		server, tool, _ = strings.Cut(name, "__")
	}
	if server == "" || tool == "" {
		return "", name
	}
	return server, tool
}

// Flags of a text that is not what it looks like to a reader.
const (
	FlagBidi   = "bidi_characters"   // controls that change the order it is shown in
	FlagTags   = "tag_characters"    // letters that are never shown
	FlagHidden = "hidden_characters" // other characters that are never shown, in a row
)

// hiddenRun is how many invisible characters in a row are hidden text. Emoji
// have up to two together, and Persian, Arabic and Hindi use single ones.
const hiddenRun = 3

// tagFlags are the emoji that are made of tag characters.
var tagFlags = func() *strings.Replacer {
	var pairs []string
	for _, region := range []string{"gbeng", "gbsct", "gbwls"} {
		flag := "\U0001F3F4"
		for _, c := range region {
			flag += string(0xE0000 + c)
		}
		pairs = append(pairs, flag+"\U000E007F", "")
	}
	return strings.NewReplacer(pairs...)
}()

// TextFlags are the flags of a text, sorted; nil for none.
func TextFlags(text string) []string {
	if !strings.ContainsFunc(text, templates.Invisible) {
		return nil
	}
	if strings.ContainsRune(text, 0x1F3F4) {
		text = tagFlags.Replace(text)
	}
	found := map[string]bool{}
	run, before := 0, rune(0)
	for _, r := range text {
		switch {
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			found[FlagBidi] = true
		case r >= 0xE0000 && r <= 0xE007F:
			found[FlagTags] = true
		case r >= 0xE0100 && r <= 0xE01EF && !unicode.Is(unicode.Han, before):
			found[FlagHidden] = true // they pick a form of a Han character
		}
		switch r {
		case 0x2800, 0xFFFC, 0xFFFD: // blank, but there to be seen
			run = 0
		default:
			if run++; !templates.Invisible(r) {
				run = 0
			}
		}
		if run == hiddenRun {
			found[FlagHidden] = true
		}
		before = r
	}
	var out []string
	for flag := range found {
		out = append(out, flag)
	}
	slices.Sort(out)
	return out
}

// Text is the definition as Pin takes it. It is content, for a reader who may see
// what the call had.
func (d Definition) Text() string { return d.body }
