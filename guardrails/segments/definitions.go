package segments

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
)

// Tool definitions (Options.ToolDefinitions): each tool a request offers the
// model is a unit of Role system and Kind tool_definition, named after the
// tool, whose text is the definition's raw JSON (name, description and
// parameter schema as the model is shown them). A definition is never
// rewritten, only removed from its array (RemovalEdits).

// ErrUnremovable is a removal that cannot be written into the body: it
// would leave a tools array empty, or the request forces a tool it removes
// (tool_choice). The caller blocks the request instead.
var ErrUnremovable = errors.New("segments: the tool definitions cannot be removed in place")

// definition opens a unit for the tool definition def, element elem of the
// array at arrayPath, named name.
func (x *extraction) definition(def *node, arrayPath string, elem int, name string) {
	if def.is(nodeObject) {
		x.definitionText(string(x.body[def.start:def.end]), arrayPath, elem, name)
	}
}

// definitionText is definition with the text to scan.
func (x *extraction) definitionText(text, arrayPath string, elem int, name string) {
	if !x.opts.ToolDefinitions {
		return
	}
	path := pointerIndex(arrayPath, elem)
	u := x.open(path, wholeNone, guardrails.Segment{Role: guardrails.RoleSystem, Kind: guardrails.KindToolDefinition, ToolName: name})
	u.Message = -1
	u.removeArray, u.removeElem = arrayPath, elem
	x.detect(u, text)
}

// definitions reads the tools of a request root in format.
func (x *extraction) definitions(format string, root *node) error {
	if !x.opts.ToolDefinitions {
		return nil
	}
	switch format {
	case FormatOpenAI, FormatOllama:
		if err := x.strict(root, "", "tools", "functions"); err != nil {
			return err
		}
		for i, t := range root.get("tools").elems() {
			fn := t.get("function")
			name := x.str(fn.get("name"))
			if name == "" {
				name = x.str(t.get("name")) // custom and other tool types
			}
			x.definition(t, "/tools", i, name)
		}
		for i, fn := range root.get("functions").elems() {
			x.definition(fn, "/functions", i, x.str(fn.get("name")))
		}
	case FormatAnthropic:
		if err := x.strict(root, "", "tools"); err != nil {
			return err
		}
		for i, t := range root.get("tools").elems() {
			x.definition(t, "/tools", i, x.str(t.get("name")))
		}
	case FormatGoogleAI, FormatVertex:
		if err := x.strict(root, "", "tools"); err != nil {
			return err
		}
		for i, t := range root.get("tools").elems() {
			decls, key, err := x.alias(t, pointerIndex("/tools", i), "functionDeclarations", "function_declarations")
			if err != nil {
				return err
			}
			arr := pointer(pointerIndex("/tools", i), key)
			for j, d := range decls.elems() {
				x.definition(d, arr, j, x.str(d.get("name")))
			}
		}
	case FormatOpenAIResponses:
		return x.responsesDefinitions(root)
	case FormatBedrock:
		if root.get("anthropic_version") != nil {
			return x.definitions(FormatAnthropic, root)
		}
		if err := x.strict(root, "", "toolConfig"); err != nil {
			return err
		}
		for i, t := range root.get("toolConfig").get("tools").elems() {
			if spec := t.get("toolSpec"); spec.is(nodeObject) {
				x.definition(t, "/toolConfig/tools", i, x.str(spec.get("name")))
			}
		}
	}
	return nil
}

// ResponsesToolDefinitions reads the function, custom and namespace tools of
// an OpenAI Responses request, in tools[] and in the tools[] of its
// additional_tools and tool_search_output input items, as units like the
// other formats'. Entries of other types (built-in tools, MCP servers) are
// skipped in all of them. A body in which the tools cannot be told for
// certain (a repeated or differently cased key) is an error.
func ResponsesToolDefinitions(body []byte) ([]Unit, error) {
	root, err := parseTree(body)
	if err != nil {
		return nil, err
	}
	if root.kind != nodeObject {
		return nil, fmt.Errorf("%w: not a JSON object", ErrUnrecognisedBody)
	}
	x := newExtraction(body)
	x.opts.ToolDefinitions = true
	if err := x.responsesDefinitions(root); err != nil {
		return nil, err
	}
	x.finish()
	return x.result(), nil
}

// GenericResponses is Generic for an OpenAI Responses request, with its tool
// definitions as units of their own (ResponsesToolDefinitions) and no longer
// part of the generic unit: each string is in one unit, so what is done to
// one never touches the other. Tools ResponsesToolDefinitions skips stay in
// the generic unit.
func GenericResponses(body []byte) ([]Unit, error) {
	root, err := parseTree(body)
	if err != nil {
		return nil, err
	}
	x := newExtraction(body)
	x.opts.ToolDefinitions = true
	x.omit = map[*node]bool{}
	if err := x.responsesDefinitions(root); err != nil {
		return nil, err
	}
	x.generic(root)
	x.finish()
	return x.result(), nil
}

func (x *extraction) responsesDefinitions(root *node) error {
	if err := x.strict(root, "", "input", "tools"); err != nil {
		return err
	}
	if err := x.responsesTools(root.get("tools"), "/tools"); err != nil {
		return err
	}
	for i, item := range root.get("input").elems() {
		path := pointerIndex("/input", i)
		if err := x.strict(item, path, "type", "tools"); err != nil {
			return err
		}
		if !responsesToolItem(x.str(item.get("type"))) {
			continue
		}
		if err := x.responsesTools(item.get("tools"), pointer(path, "tools")); err != nil {
			return err
		}
	}
	return nil
}

// responsesTools opens units for the function, custom and namespace tools of
// the array tools at path.
func (x *extraction) responsesTools(tools *node, path string) error {
	for i, t := range tools.elems() {
		if err := x.strict(t, pointerIndex(path, i), "type"); err != nil {
			return err
		}
		switch x.str(t.get("type")) {
		case "function", "custom":
			x.definition(t, path, i, x.str(t.get("name")))
		case toolNamespace:
			x.namespace(t, path, i)
		default:
			continue
		}
		if x.omit != nil {
			x.omit[t] = true
		}
	}
	return nil
}

// toolNamespace is the type of a Responses tool that holds other tools.
const toolNamespace = "namespace"

// namespace opens units for the namespace tool ns, element elem of the array
// at arrayPath: one for the namespace itself (its name, description and any
// other member but tools), whose removal takes its tools along, and one for
// each of its tools, whatever their type. A namespace whose tools are not an
// array of objects is one unit with all of its text.
func (x *extraction) namespace(ns *node, arrayPath string, elem int) {
	name, tools := x.str(ns.get("name")), ns.get("tools")
	readable := tools.is(nodeArray)
	for _, t := range tools.elems() {
		readable = readable && t.is(nodeObject)
	}
	if !readable {
		x.definition(ns, arrayPath, elem, name)
		return
	}
	var own []string
	for i, k := range ns.keys {
		if v := ns.vals[i]; v != tools {
			own = append(own, string(encodeString(k))+":"+string(x.body[v.start:v.end]))
		}
	}
	x.definitionText("{"+strings.Join(own, ",")+"}", arrayPath, elem, name)
	path := pointer(pointerIndex(arrayPath, elem), "tools")
	for i, t := range tools.elems() {
		x.definition(t, path, i, x.str(t.get("name")))
	}
}

// RemovalEdits are the edits that drop the definition units from their
// arrays in body (format names the request format, for tool_choice). A
// namespace left without tools goes as a whole, as OpenAI refuses an empty
// one; a tool search left without any has found none. It returns
// ErrUnremovable when a removal would leave any other array empty or the
// request forces a removed tool, alone or in a namespace.
func RemovalEdits(format string, body []byte, units []Unit) ([]Edit, error) {
	root, err := parseTree(body)
	if err != nil {
		return nil, err
	}
	drop := &removal{}
	removed := map[string]bool{}
	for _, u := range units {
		if u.removeArray == "" {
			return nil, fmt.Errorf("%w: unit %d is not a tool definition", ErrUnremovable, u.Index)
		}
		drop.at(u.removeArray).elem(u.removeElem).gone = true
		removed[u.ToolName] = true
	}
	x := &extraction{body: body}
	if _, err := drop.settle(x, root); err != nil {
		return nil, err
	}
	drop.names(x, removed)
	if forced := forcedTool(format, root, body); forced != "" && removed[forced] {
		return nil, fmt.Errorf("%w: tool_choice forces a removed tool", ErrUnremovable)
	}
	return drop.edits(body, nil), nil
}

// removal is a node of the body on the way to an element to remove, or that
// element (gone). Only such nodes have one, so every walk below costs what
// the removals and the changed arrays do, whatever else the body holds.
type removal struct {
	gone bool
	path string // JSON Pointer
	kids map[string]*removal
	// node and order (kids in body order) are set by settle.
	node  *node
	order []*removal
}

// at is the removal for the node at path below r, the root.
func (r *removal) at(path string) *removal {
	for i := 0; i < len(path); {
		end := i + 1
		for end < len(path) && path[end] != '/' {
			end++
		}
		r = r.kid(path[i+1:end], path[:end])
		i = end
	}
	return r
}

func (r *removal) elem(i int) *removal {
	return r.kid(strconv.Itoa(i), r.path)
}

func (r *removal) kid(token, path string) *removal {
	k := r.kids[token]
	if k == nil {
		if r.kids == nil {
			r.kids = map[string]*removal{}
		}
		k = &removal{path: path}
		r.kids[token] = k
	}
	return k
}

// settle finds the nodes of r and the removals below it, from the inside out,
// and marks the namespaces left without tools as gone. emptied reports that n
// is an array that loses all its elements, or a namespace that loses all its
// tools.
func (r *removal) settle(x *extraction, n *node) (emptied bool, err error) {
	r.node = n
	if r.gone || len(r.kids) == 0 {
		return false, nil
	}
	gone := 0
	for token, k := range r.kids {
		var child *node
		if i, ok := arrayIndex(token); ok && n.is(nodeArray) && i < len(n.vals) {
			child = n.vals[i]
		} else if !k.gone {
			child = n.get(strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~"))
		}
		if child == nil {
			return false, fmt.Errorf("%w: %s is not an array with that element", ErrUnremovable, maskPath(r.path))
		}
		kidEmptied, err := k.settle(x, child)
		if err != nil {
			return false, err
		}
		switch {
		case !kidEmptied:
		case n.is(nodeArray) && child.is(nodeObject):
			k.gone = true
		case token == "tools" && x.str(n.get("type")) == toolNamespace:
			emptied = true
		case token == "tools" && x.str(n.get("type")) == responsesToolSearchOutput:
			// A search may find nothing.
		default:
			return false, fmt.Errorf("%w: it would leave %s empty", ErrUnremovable, maskPath(k.path))
		}
		if k.gone {
			gone++
		}
		r.order = append(r.order, k)
	}
	slices.SortFunc(r.order, func(a, b *removal) int { return a.node.start - b.node.start })
	return emptied || n.is(nodeArray) && gone == len(n.vals), nil
}

// names adds the names of the namespaces that are gone, and of every tool in
// them, to removed.
func (r *removal) names(x *extraction, removed map[string]bool) {
	if r.gone {
		namespaceNames(x, r.node, removed)
		return
	}
	for _, k := range r.order {
		k.names(x, removed)
	}
}

func namespaceNames(x *extraction, tool *node, removed map[string]bool) {
	if x.str(tool.get("type")) != toolNamespace {
		return
	}
	removed[x.str(tool.get("name"))] = true
	for _, t := range tool.get("tools").elems() {
		removed[x.str(t.get("name"))] = true
		namespaceNames(x, t, removed)
	}
}

// edits appends one edit for each outermost array that loses an element.
func (r *removal) edits(body []byte, edits []Edit) []Edit {
	if r.losesElement() {
		var b strings.Builder
		r.write(&b, body)
		return append(edits, Edit{Path: r.path, Value: []byte(b.String())})
	}
	for _, k := range r.order {
		edits = k.edits(body, edits)
	}
	return edits
}

func (r *removal) losesElement() bool {
	return slices.ContainsFunc(r.order, func(k *removal) bool { return k.gone })
}

// write writes the node of r without what is gone, everything else as in body.
func (r *removal) write(b *strings.Builder, body []byte) {
	kids := r.order
	if !r.losesElement() {
		at := r.node.start
		for _, k := range kids {
			b.Write(body[at:k.node.start])
			k.write(b, body)
			at = k.node.end
		}
		b.Write(body[at:r.node.end])
		return
	}
	b.WriteByte('[')
	first := true
	for _, v := range r.node.vals {
		var k *removal
		if len(kids) > 0 && kids[0].node == v {
			k, kids = kids[0], kids[1:]
		}
		if k != nil && k.gone {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		if k != nil {
			k.write(b, body)
		} else {
			b.Write(body[v.start:v.end])
		}
	}
	b.WriteByte(']')
}

// forcedTool is the tool a request forces the model to call, if any:
// OpenAI tool_choice {"type": "function", "function": {"name"}} (Responses:
// {"type": "function", "name"}), Anthropic {"type": "tool", "name"}, Bedrock
// toolConfig.toolChoice.tool.name. Google's allowedFunctionNames restricts
// rather than forces, and is checked by the vendor.
func forcedTool(format string, root *node, body []byte) string {
	x := &extraction{body: body}
	tc := root.get("tool_choice")
	switch {
	case tc.is(nodeObject) && x.str(tc.get("function").get("name")) != "":
		return x.str(tc.get("function").get("name"))
	case tc.is(nodeObject) && x.str(tc.get("name")) != "":
		return x.str(tc.get("name"))
	}
	if format == FormatBedrock {
		return x.str(root.get("toolConfig").get("toolChoice").get("tool").get("name"))
	}
	return ""
}
