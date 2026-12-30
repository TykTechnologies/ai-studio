package contextledger

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ErrNotCovered is returned for a body the ledger has no row for. The
// message holds no content.
var ErrNotCovered = errors.New("contextledger: not covered")

// ErrTooLarge is the ErrNotCovered of a body with more than MaxBlocks blocks or
// maxValues JSON values.
var ErrTooLarge = fmt.Errorf("%w: too large", ErrNotCovered)

// Request is a request body as the rules of FPVersion read it. It holds
// content, as Block does.
type Request struct {
	Static   []Block // tools and system prompt, client_meta blocks included
	Messages []Block
	// StaticElements are what Key.StaticDigest takes.
	StaticElements []StaticElement
	// Markers are the first MaxCacheMarkers cache markers.
	Markers []CacheMarker
	// Settings is what Key.Settings takes.
	Settings []byte
	// PromptCacheKey is "" when there is none.
	PromptCacheKey string
}

// ReadRequest reads a request body in one of the wire formats. It returns
// ErrNotCovered for one the ledger has no row for, and stops with ErrTooLarge
// once a body is over a limit.
func ReadRequest(format string, body []byte) (req *Request, err error) {
	defer recoverRefusal(&err)
	r, q := newReader(format, body)
	switch format {
	case FormatAnthropic:
		r.anthropic(q)
	case FormatOpenAI:
		r.chat(q)
	case FormatOpenAIResponses:
		r.responses(q)
	case FormatGoogleAI:
		r.google(q)
	}
	req = &r.req
	req.Settings = settings(format, q)
	if format == FormatOpenAI || format == FormatOpenAIResponses {
		req.PromptCacheKey = str(q, "prompt_cache_key")
	}
	return req, nil
}

// ReadResponse reads the blocks of a response body: those its message has
// when it is sent back in a later request. ReadStream reads a streamed one.
func ReadResponse(format string, body []byte) (blocks []Block, err error) {
	defer recoverRefusal(&err)
	r, q := newReader(format, body)
	return r.answer(q), nil
}

func (r *reader) answer(q *object) []Block {
	r.leading, r.response = false, true
	switch r.format {
	case FormatAnthropic:
		r.content(RoleAssistant, q.get("content"))
	case FormatOpenAI:
		for _, c := range objects(list(q, "choices")) {
			if m := obj(c, "message"); m != nil {
				r.chatMessage(m, "assistant")
			}
		}
	case FormatOpenAIResponses:
		r.items(list(q, "output"))
	case FormatGoogleAI:
		for _, c := range loose(q.get("candidates")) {
			if m := obj(c, "content"); m != nil {
				r.googleParts(RoleAssistant, m)
			}
		}
	}
	return r.req.Messages
}

// refusal is the panic a reader stops with. Every malformed member ends the
// whole read, so errors would only be passed up.
type refusal string

func refuse(why string) { panic(refusal(why)) }

const tooLarge refusal = "too large"

func recoverRefusal(err *error) {
	switch why := recover().(type) {
	case nil:
	case refusal:
		if why == tooLarge {
			*err = ErrTooLarge
			return
		}
		*err = fmt.Errorf("%w: %s", ErrNotCovered, string(why))
	default:
		panic(why)
	}
}

// skipRefusal drops the refusal of a text that need not be JSON. One that is too
// large still ends the whole read.
func skipRefusal() {
	switch why := recover().(type) {
	case nil:
	case refusal:
		if why == tooLarge {
			panic(why)
		}
	default:
		panic(why)
	}
}

// Reading members. A null member counts as absent; one of another type than
// the vendor documents ends the read.

func wrongType() { refuse("a member of another type than documented") }

func as[T any](v any) (out T) {
	if v == nil {
		return out
	}
	out, ok := v.(T)
	if !ok {
		wrongType()
	}
	return out
}

func str(o *object, name string) string   { return as[string](o.get(name)) }
func boolean(o *object, name string) bool { return as[bool](o.get(name)) }
func list(o *object, name string) []any   { return as[[]any](o.get(name)) }
func obj(o *object, name string) *object  { return as[*object](o.get(name)) }

func objects(vs []any) []*object {
	out := make([]*object, len(vs))
	for i, v := range vs {
		if out[i] = as[*object](v); out[i] == nil {
			wrongType()
		}
	}
	return out
}

// either returns a member Google accepts in camelCase and in snake_case.
func either(o *object, camel string) any {
	if v := o.get(camel); v != nil {
		return v
	}
	return o.get(snakeCase(camel))
}

func snakeCase(camel string) string {
	var out strings.Builder
	for _, c := range camel {
		if c >= 'A' && c <= 'Z' {
			out.WriteByte('_')
			c += 'a' - 'A'
		}
		out.WriteRune(c)
	}
	return out.String()
}

// loose reads a list for which Google also accepts a lone object.
func loose(v any) []*object {
	if o, ok := v.(*object); ok {
		return []*object{o}
	}
	return objects(as[[]any](v))
}

// Cache markers.

var (
	markerNames = []string{"cache_control", "prompt_cache_breakpoint"}
	markerTTL   = regexp.MustCompile(`^([0-9]{1,6})([smh])$`)
)

// marks returns the TTLs, in seconds, of the markers on the places that are
// objects.
func marks(places ...any) (ttls []int) {
	for _, place := range places {
		o, ok := place.(*object)
		if !ok {
			continue
		}
		for _, name := range markerNames {
			if marker := o.get(name); marker != nil {
				ttls = append(ttls, ttlSeconds(marker))
			}
		}
	}
	return ttls
}

func ttlSeconds(marker any) int {
	o, ok := marker.(*object)
	if !ok {
		return 0
	}
	ttl, _ := o.get("ttl").(string)
	m := markerTTL.FindStringSubmatch(ttl)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour}[m[2]]
	return n * int(unit/time.Second)
}

func unmarked(o *object) *object { return o.without(markerNames...) }

// unmarkedElement removes the markers a vendor accepts on a content element
// and on the elements of its source, and returns their TTLs.
func unmarkedElement(e *object) (*object, []int) {
	ttls, out := marks(e), unmarked(e)
	source, _ := out.get("source").(*object)
	if source == nil {
		return out, ttls
	}
	inner, ok := source.get("content").([]any)
	if !ok {
		return out, ttls
	}
	ttls = append(ttls, marks(inner...)...)
	inner = slices.Clone(inner)
	for i := range inner {
		if o, ok := inner[i].(*object); ok {
			inner[i] = unmarked(o)
		}
	}
	return out.with("source", source.with("content", inner)), ttls
}

var ignored = []string{"id", "tool_use_id", "call_id", "tool_call_id", "status", "caller", "annotations", "logprobs", "phase"}

// Bodies.

type blockBody struct {
	form Form
	body string
}

func textBody(s string) blockBody { return blockBody{FormText, s} }
func jsonBody(v any) blockBody    { return blockBody{FormJSON, canonical(v)} }

// withoutDescription is a JSON object without that member, "" for anything else.
func withoutDescription(body string) (out string) {
	defer skipRefusal()
	if args, ok := parseJSON([]byte(body)).(*object); ok {
		out = canonical(args.without("description"))
	}
	return out
}

// value is the body of arguments: text for a string, else JSON.
func value(v any) blockBody {
	switch v := v.(type) {
	case nil:
		return textBody("")
	case string:
		return textBody(v)
	}
	return jsonBody(v)
}

// IsText reports whether a content element of this type is text.
func IsText(v any) bool {
	switch v {
	case "text", "input_text", "output_text":
		return true
	}
	return false
}

// result is the body of a tool result's content, with the TTLs of the
// markers in it.
func result(v any) (blockBody, []int) {
	elems, ok := v.([]any)
	if !ok {
		return value(v), nil
	}
	if len(elems) == 1 {
		if e, ok := elems[0].(*object); ok && IsText(e.get("type")) {
			return textBody(str(e, "text")), marks(e)
		}
	}
	var ttls []int
	out := make([]any, len(elems))
	for i, e := range elems {
		if o, ok := e.(*object); ok {
			o, inner := unmarkedElement(o)
			ttls = append(ttls, inner...)
			e = o.without(ignored...)
		}
		out[i] = e
	}
	return jsonBody(out), ttls
}

type reader struct {
	format string
	req    Request
	// leading: no message has ended the static part yet.
	leading  bool
	response bool
}

func newReader(format string, body []byte) (*reader, *object) {
	if _, ok := CacheSettings[format]; !ok {
		refuse("not a covered wire format")
	}
	q, ok := parseJSON(body).(*object)
	if !ok {
		refuse("not a JSON object")
	}
	return &reader{format: format, leading: true}, q
}

// add adds a block, unless it is an empty text. raw is the element for the
// static digest, and ttls are those of its markers.
func (r *reader) add(static bool, b Block, body blockBody, raw *object, ttls []int) {
	// A namespace passes here before its tools, so what they repeat is short.
	if len(b.Name) > MaxNameBytes || strings.Contains(b.Name, "\x00") {
		refuse("a name that cannot be stored")
	}
	b.Form, b.Body = body.form, body.body
	if b.Kind == KindToolCall && (b.Name == "Bash" || b.Name == "bash") {
		b.covered = withoutDescription(b.Body)
	}
	if (b.Kind == KindText || b.Kind == KindReasoning) && b.Form == FormText && b.Body == "" {
		return
	}
	blocks, part := &r.req.Messages, MarkerInMessages
	if static {
		blocks, part = &r.req.Static, MarkerInStatic
	}
	if len(r.req.Static)+len(r.req.Messages) >= MaxBlocks {
		panic(tooLarge)
	}
	for _, ttl := range ttls[:min(len(ttls), MaxCacheMarkers-len(r.req.Markers))] {
		r.req.Markers = append(r.req.Markers, CacheMarker{Part: part, Block: len(*blocks), TTLSeconds: ttl})
	}
	*blocks = append(*blocks, b)
	if static && b.Kind != KindClientMeta {
		r.req.StaticElements = append(r.req.StaticElements, StaticElement{Kind: b.Kind, Role: b.Role, JSON: appendJSON(nil, raw, true)})
	}
}

func (r *reader) message(role Role) {
	r.leading = r.leading && (role == RoleSystem || role == RoleDeveloper)
}

func roleOf(o *object) Role {
	switch str(o, "role") {
	case "system":
		return RoleSystem
	case "developer":
		return RoleDeveloper
	case "assistant", "model":
		return RoleAssistant
	}
	return RoleUser
}

func (r *reader) tools(ts []any, role Role, static bool, prefix string) {
	for _, t := range objects(ts) {
		out, places, name := unmarked(t), []any{t}, ""
		if inner, key := innerOf(t); inner != nil {
			name = str(inner, "name")
			out = out.with(key, unmarked(inner))
			places = append(places, inner)
		} else {
			name = str(t, "name")
		}
		if name == "" {
			name = str(t, "type")
		}
		name = prefix + name
		var nested []any
		if t.get("type") == "namespace" {
			if nested = list(t, "tools"); nested != nil {
				out = out.without("tools")
			}
		}
		r.add(static, Block{Kind: KindToolDef, Role: role, Name: name}, jsonBody(out), out, marks(places...))
		if nested != nil {
			r.tools(nested, role, static, name+"/")
		}
	}
}

// innerOf returns the function or custom object of a chat tool or tool call.
func innerOf(o *object) (inner *object, key string) {
	for _, key := range []string{"function", "custom"} {
		if inner := obj(o, key); inner != nil {
			return inner, key
		}
	}
	return nil, ""
}

func textElement(text string) *object {
	return &object{members: []member{{"type", "text"}, {"text", text}}}
}

// content reads a message's content: a string or a list of elements.
func (r *reader) content(role Role, c any) {
	if s, ok := c.(string); ok {
		r.element(role, textElement(s))
		return
	}
	for _, e := range objects(as[[]any](c)) {
		r.element(role, e)
	}
}

// element reads a content element or a Responses item that is no message.
func (r *reader) element(role Role, e *object) {
	typ := str(e, "type")
	out, ttls := unmarkedElement(e)
	name, callID := str(e, "name"), str(e, "call_id")
	space := str(e, "namespace")
	if server := str(e, "server_name"); space == "" {
		space = server
	}
	if space != "" {
		name = space + "/" + name
	}
	add := func(kind Kind, name string, body blockBody, toolID string) {
		r.add(r.leading, Block{Kind: kind, Role: role, Name: name, ToolID: toolID}, body, out, ttls)
	}

	switch {
	case IsText(typ):
		text, kind := str(e, "text"), KindText
		if r.leading && r.format == FormatAnthropic && strings.HasPrefix(text, billingHeader) && !strings.Contains(text, "\n") {
			kind = KindClientMeta
		}
		add(kind, "", textBody(text), "")
	case typ == "tool_use" || typ == "server_tool_use" || typ == "mcp_tool_use":
		add(KindToolCall, name, value(e.get("input")), str(e, "id"))
	case typ == "function_call":
		add(KindToolCall, name, value(e.get("arguments")), callID)
	case typ == "custom_tool_call":
		add(KindToolCall, name, value(e.get("input")), callID)
	case typ == "tool_search_call":
		add(KindToolCall, "tool_search", value(e.get("arguments")), callID)
	case strings.HasSuffix(typ, "_call"):
		if typ == "image_generation_call" && str(e, "result") == "" && !r.response {
			refuse("an image the vendor stores")
		}
		if name == "" {
			name = typ
		}
		add(KindToolCall, name, jsonBody(out.without(ignored...)), callID)
	case typ == "tool_search_output":
		tools := list(e, "tools")
		ttls = append(ttls, marks(tools...)...)
		found := make([]any, len(tools))
		for i, t := range objects(tools) {
			found[i] = unmarked(t)
		}
		r.add(r.leading, Block{Kind: KindToolResult, Role: role, ToolID: callID, found: true}, jsonBody(found), out, ttls)
	case typ == "tool_result" || strings.HasSuffix(typ, "_tool_result"):
		body, inner := result(e.get("content"))
		if boolean(e, "is_error") {
			body.form = map[Form]Form{FormText: FormErrorText, FormJSON: FormErrorJSON}[body.form]
		}
		ttls = append(ttls, inner...)
		add(KindToolResult, "", body, str(e, "tool_use_id"))
	case strings.HasSuffix(typ, "_output"):
		body, inner := result(e.get("output"))
		ttls = append(ttls, inner...)
		add(KindToolResult, "", body, callID)
	case typ == "thinking" || typ == "redacted_thinking" || typ == "reasoning":
		signature, data, encrypted := str(e, "signature"), str(e, "data"), str(e, "encrypted_content")
		for _, sealed := range []string{signature, data, encrypted} {
			if sealed != "" {
				add(KindReasoning, "", textBody(sealed), "")
				return
			}
		}
		if typ == "reasoning" && !r.response && len(list(e, "content")) == 0 {
			refuse("reasoning the vendor stores")
		}
		add(KindReasoning, "", jsonBody(out.without(ignored...).without("type")), "")
	case typ == "item_reference":
		refuse("an item the vendor stores")
	default:
		add(KindOther, typ, jsonBody(out.without(ignored...)), "")
	}
}

const billingHeader = "x-anthropic-billing-header:"

func (r *reader) anthropic(q *object) {
	if marker := q.get("cache_control"); marker != nil {
		r.req.Markers = append(r.req.Markers, CacheMarker{Part: MarkerOnRequest, TTLSeconds: ttlSeconds(marker)})
	}
	r.tools(list(q, "tools"), RoleNone, true, "")
	r.content(RoleSystem, q.get("system"))
	r.leading = false
	for _, m := range objects(list(q, "messages")) {
		r.content(roleOf(m), m.get("content"))
	}
}

func (r *reader) chat(q *object) {
	r.tools(list(q, "tools"), RoleNone, true, "")
	r.tools(list(q, "functions"), RoleNone, true, "")
	for _, m := range objects(list(q, "messages")) {
		r.chatMessage(m, str(m, "role"))
	}
}

func (r *reader) chatMessage(m *object, wireRole string) {
	role := roleOf(&object{members: []member{{"role", wireRole}}})
	r.message(role)
	if obj(m, "audio") != nil && !r.response {
		refuse("audio the vendor stores")
	}
	if wireRole == "tool" || wireRole == "function" {
		c := m.get("content")
		if _, ok := c.(string); !ok {
			_ = as[[]any](c)
		}
		body, inner := result(c)
		r.add(false, Block{Kind: KindToolResult, Role: role, ToolID: str(m, "tool_call_id")}, body, nil, append(marks(m), inner...))
		return
	}
	thought, other := str(m, "reasoning_content"), str(m, "reasoning")
	if thought == "" {
		thought = other
	}
	raw := &object{members: []member{{"type", "reasoning"}, {"text", thought}}}
	r.add(r.leading, Block{Kind: KindReasoning, Role: role}, textBody(thought), raw, nil)
	r.content(role, m.get("content"))
	if refused := str(m, "refusal"); refused != "" {
		raw := &object{members: []member{{"type", "refusal"}, {"refusal", refused}}}
		r.add(r.leading, Block{Kind: KindOther, Role: role, Name: "refusal"}, textBody(refused), raw, nil)
	}
	for _, c := range objects(list(m, "tool_calls")) {
		r.chatCall(role, c)
	}
	if old := obj(m, "function_call"); old != nil {
		r.chatCall(role, &object{members: []member{{"function", old}}})
	}
}

func (r *reader) chatCall(role Role, c *object) {
	b := Block{Kind: KindToolCall, Role: role, ToolID: str(c, "id")}
	out := unmarked(c)
	var body blockBody
	switch inner, key := innerOf(c); key {
	case "function":
		b.Name, body = str(inner, "name"), value(inner.get("arguments"))
	case "custom":
		b.Name, body = str(inner, "name"), value(inner.get("input"))
	default:
		b.Name, body = str(c, "type"), jsonBody(out.without(ignored...))
	}
	r.add(r.leading, b, body, out, marks(c))
}

func (r *reader) responses(q *object) {
	for _, name := range []string{"previous_response_id", "conversation", "prompt"} {
		if q.get(name) != nil {
			refuse("context the vendor stores")
		}
	}
	r.tools(list(q, "tools"), RoleNone, true, "")
	r.content(RoleSystem, str(q, "instructions"))
	if text, ok := q.get("input").(string); ok {
		r.message(RoleUser)
		r.content(RoleUser, text)
		return
	}
	r.items(list(q, "input"))
}

func (r *reader) items(items []any) {
	for _, i := range objects(items) {
		typ, role := str(i, "type"), roleOf(i)
		if typ == "" && str(i, "role") == "" {
			refuse("an item the vendor stores")
		}
		isMessage := typ == "" || typ == "message"
		switch {
		case typ == "additional_tools":
			r.tools(list(i, "tools"), role, r.leading, "")
			continue
		case isMessage:
		case strings.HasSuffix(typ, "_output"):
			role = RoleUser
		default:
			role = RoleAssistant
		}
		r.message(role)
		if isMessage {
			r.content(role, i.get("content"))
		} else {
			r.element(role, i)
		}
	}
}

func (r *reader) google(q *object) {
	if either(q, "cachedContent") != nil {
		refuse("context the vendor stores")
	}
	for _, t := range loose(q.get("tools")) {
		for _, m := range t.members {
			switch {
			case m.key == "functionDeclarations" || m.key == "function_declarations":
				for _, f := range loose(m.value) {
					r.add(true, Block{Kind: KindToolDef, Role: RoleNone, Name: str(f, "name")}, jsonBody(f), f, nil)
				}
			case m.value != nil:
				r.add(true, Block{Kind: KindToolDef, Role: RoleNone, Name: m.key}, jsonBody(m.value), &object{members: []member{m}}, nil)
			}
		}
	}
	if system := as[*object](either(q, "systemInstruction")); system != nil {
		r.googleParts(RoleSystem, system)
	}
	r.leading = false
	for _, m := range loose(q.get("contents")) {
		r.googleParts(roleOf(m), m)
	}
}

func (r *reader) googleParts(role Role, m *object) {
	for _, p := range loose(m.get("parts")) {
		call, answer := as[*object](either(p, "functionCall")), as[*object](either(p, "functionResponse"))
		text, thought := str(p, "text"), boolean(p, "thought")
		b := Block{Role: role}
		var body blockBody
		switch {
		case call != nil:
			b.Kind, b.Name, b.ToolID, body = KindToolCall, str(call, "name"), str(call, "id"), value(call.get("args"))
		case answer != nil:
			b.Kind, b.Name, b.ToolID = KindToolResult, str(answer, "name"), str(answer, "id")
			body = jsonBody(answer.without("id", "name"))
		case p.get("text") != nil:
			if b.Kind = KindText; thought {
				b.Kind = KindReasoning
			}
			body = textBody(text)
		default:
			rest := p.without("thoughtSignature", "thought_signature")
			names := make([]string, len(rest.members))
			for i, m := range rest.members {
				names[i] = m.key
			}
			slices.Sort(names)
			b.Kind, b.Name, body = KindOther, strings.Join(names, ","), jsonBody(rest)
		}
		r.add(r.leading, b, body, p, nil)
	}
}

// settings is the canonical JSON object of the CacheSettings q has, by path.
func settings(format string, q *object) []byte {
	out := &object{}
	for _, path := range CacheSettings[format] {
		var v any = q
		for _, name := range strings.Split(path, ".") {
			o := as[*object](v)
			switch {
			case o == nil:
				v = nil
			case format == FormatGoogleAI:
				v = either(o, name)
			default:
				v = o.get(name)
			}
		}
		if v != nil {
			out.set(path, v)
		}
	}
	return appendJSON(nil, out, false)
}
