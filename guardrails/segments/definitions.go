package segments

import (
	"errors"
	"fmt"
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
// additional_tools input items, as units like the other formats'. Entries of
// other types (built-in tools, MCP servers) are skipped in both places. A
// body in which the tools cannot be told for certain (a repeated or
// differently cased key) is an error.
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
	if err := x.responsesDefinitions(root); err != nil {
		return nil, err
	}
	x.omit = map[*node]bool{}
	for _, u := range x.units {
		x.omit[root.resolve(u.Path)] = true
	}
	x.generic(root)
	x.finish()
	return x.result(), nil
}

func (x *extraction) responsesDefinitions(root *node) error {
	if err := x.strict(root, "", "tools"); err != nil {
		return err
	}
	x.responsesTools(root.get("tools"), "/tools")
	for i, item := range root.get("input").elems() {
		if x.str(item.get("type")) != responsesAdditionalTools {
			continue
		}
		path := pointerIndex("/input", i)
		if err := x.strict(item, path, "tools"); err != nil {
			return err
		}
		x.responsesTools(item.get("tools"), pointer(path, "tools"))
	}
	return nil
}

// responsesTools opens units for the function, custom and namespace tools of
// the array tools at path.
func (x *extraction) responsesTools(tools *node, path string) {
	for i, t := range tools.elems() {
		switch x.str(t.get("type")) {
		case "function", "custom":
			x.definition(t, path, i, x.str(t.get("name")))
		case toolNamespace:
			x.namespace(t, path, i)
		}
	}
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
// one. It returns ErrUnremovable when a removal would leave any other array
// empty or the request forces a removed tool.
func RemovalEdits(format string, body []byte, units []Unit) ([]Edit, error) {
	root, err := parseTree(body)
	if err != nil {
		return nil, err
	}
	drop := map[string]map[int]bool{}
	removed := map[string]bool{}
	for _, u := range units {
		if u.removeArray == "" {
			return nil, fmt.Errorf("%w: unit %d is not a tool definition", ErrUnremovable, u.Index)
		}
		if drop[u.removeArray] == nil {
			drop[u.removeArray] = map[int]bool{}
		}
		drop[u.removeArray][u.removeElem] = true
		removed[u.ToolName] = true
	}
	if forced := forcedTool(format, root, body); forced != "" && removed[forced] {
		return nil, fmt.Errorf("%w: tool_choice forces a removed tool", ErrUnremovable)
	}
	paths := make([]string, 0, len(drop))
	for path := range drop {
		if !root.resolve(path).is(nodeArray) {
			return nil, fmt.Errorf("%w: %s is not an array", ErrUnremovable, maskPath(path))
		}
		paths = append(paths, path)
	}
	for _, path := range paths {
		dropEmptied(root, path, drop, body)
	}
	var edits []Edit
	for path := range drop {
		if insideDropped(root, path, drop, body) {
			continue // written with the outer array
		}
		value, _ := keptTools(root.resolve(path), path, drop, body)
		if value == "[]" {
			return nil, fmt.Errorf("%w: it would leave %s empty", ErrUnremovable, maskPath(path))
		}
		edits = append(edits, Edit{Path: path, Value: []byte(value)})
	}
	return edits, nil
}

// dropEmptied adds to drop the namespace whose tools array is at path when
// drop leaves that array empty, and then the namespace around it, outwards.
func dropEmptied(root *node, path string, drop map[string]map[int]bool, body []byte) {
	for len(drop[path]) == len(root.resolve(path).vals) {
		outer, elem, ok := namespaceTools(root, path, body)
		if !ok {
			return
		}
		if drop[outer] == nil {
			drop[outer] = map[int]bool{}
		}
		drop[outer][elem] = true
		path = outer
	}
}

// insideDropped reports whether the array at path lies in a namespace, at any
// depth, of another array drop changes.
func insideDropped(root *node, path string, drop map[string]map[int]bool, body []byte) bool {
	for {
		outer, _, ok := namespaceTools(root, path, body)
		if !ok {
			return false
		}
		if drop[outer] != nil {
			return true
		}
		path = outer
	}
}

// keptTools is the array arr at path without the elements drop names, in it
// and in the namespaces it keeps, at any depth. changed is false when drop
// names none.
func keptTools(arr *node, path string, drop map[string]map[int]bool, body []byte) (value string, changed bool) {
	var kept []string
	for i, v := range arr.vals {
		if drop[path][i] {
			changed = true
			continue
		}
		text := string(body[v.start:v.end])
		if tools := v.get("tools"); tools.is(nodeArray) {
			inner, innerChanged := keptTools(tools, pointer(pointerIndex(path, i), "tools"), drop, body)
			if innerChanged {
				changed = true
				text = string(body[v.start:tools.start]) + inner + string(body[tools.end:v.end])
			}
		}
		kept = append(kept, text)
	}
	return "[" + strings.Join(kept, ",") + "]", changed
}

// namespaceTools reports whether path is the tools array of a namespace, and
// where that namespace is: element elem of the array at outer.
func namespaceTools(root *node, path string, body []byte) (outer string, elem int, ok bool) {
	entry, found := strings.CutSuffix(path, "/tools")
	if !found || entry == "" {
		return "", 0, false
	}
	if typ, _ := root.resolve(entry).get("type").text(body); typ != toolNamespace {
		return "", 0, false
	}
	i := strings.LastIndexByte(entry, '/')
	elem, err := strconv.Atoi(entry[i+1:])
	return entry[:i], elem, err == nil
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
