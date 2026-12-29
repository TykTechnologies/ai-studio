package contextledger

import (
	"bytes"
	"cmp"
	"iter"
	"slices"
	"strconv"
	"strings"
)

// ReadStream reads the blocks of a streamed response, as ReadResponse does
// those of one that is not streamed. events are the payloads of its events, in
// order. A stream that failed, ended early or has a part this function does
// not know how to put together is ErrNotCovered. It stops with ErrTooLarge, and
// takes no further events, once the response is over a limit.
func ReadStream(format string, events iter.Seq[[]byte]) (blocks []Block, err error) {
	defer recoverRefusal(&err)
	if _, ok := CacheSettings[format]; !ok {
		refuse("not a covered wire format")
	}
	s := assembler{parts: map[string]*streamPart{}}
	for data := range events {
		if len(data) == 0 {
			continue
		}
		if string(bytes.TrimSpace(data)) == "[DONE]" {
			s.done = true
			continue
		}
		e, ok := s.parse(data).(*object)
		if !ok {
			refuse("not a JSON object")
		}
		if e.get("error") != nil {
			refuse("a stream that failed")
		}
		switch format {
		case FormatAnthropic:
			s.anthropic(e)
		case FormatOpenAI:
			s.chat(e)
		case FormatOpenAIResponses:
			s.responses(e)
		case FormatGoogleAI:
			s.google(e)
		}
	}
	if !s.done {
		refuse("a stream that ended early")
	}
	r := &reader{format: format}
	return r.answer(s.body(format)), nil
}

// assembler puts a streamed response together.
type assembler struct {
	done bool
	// parts are content blocks (Anthropic), messages and their tool calls
	// (chat), items (Responses) or candidates (Google), by their index.
	parts    map[string]*streamPart
	complete *object // the last Responses event has the whole response
	made     int     // parts of any kind, at most MaxBlocks
	parsed   int     // JSON values of the last text parsed, until they are kept
	kept     int     // JSON values of the texts parts are kept of, at most maxValues
}

// parse parses an event or a part of one.
func (s *assembler) parse(data []byte) (v any) {
	v, s.parsed = parseValues(data)
	return v
}

// keep counts what was parsed last, because a part keeps some of it. The pieces
// of a text are not counted: they take no more memory than in the stream.
func (s *assembler) keep() {
	if s.kept += s.parsed; s.kept > maxValues {
		panic(tooLarge)
	}
	s.parsed = 0
}

// streamPart is an object whose long members arrive in pieces.
type streamPart struct {
	index  int
	o      *object
	text   map[string]*strings.Builder
	input  strings.Builder     // an Anthropic tool's input, as JSON text
	calls  []*streamPart       // of a chat message
	byCall map[int]*streamPart // calls by their index
	pieces []any               // of a Google candidate
}

func (s *assembler) newPart(index int) *streamPart {
	if s.made++; s.made > MaxBlocks {
		panic(tooLarge)
	}
	return &streamPart{index: index, o: &object{}, text: map[string]*strings.Builder{}}
}

// part returns the part an event's index names; one without an index is 0.
func (s *assembler) part(e *object, index string) *streamPart {
	key := string(as[number](e.get(index)))
	if key == "" {
		key = "0"
	}
	p := s.parts[key]
	if p == nil {
		n, err := strconv.Atoi(key)
		if err != nil {
			wrongType()
		}
		p = s.newPart(n)
		s.parts[key] = p
	}
	return p
}

func (s *assembler) sorted() []*streamPart {
	var out []*streamPart
	for _, p := range s.parts {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *streamPart) int { return cmp.Compare(a.index, b.index) })
	return out
}

// add appends a piece of a member.
func (p *streamPart) add(member, piece string) {
	if piece == "" {
		return
	}
	b := p.text[member]
	if b == nil {
		b = &strings.Builder{}
		b.WriteString(str(p.o, member))
		p.text[member] = b
	}
	b.WriteString(piece)
}

func (p *streamPart) finish() *object {
	for member, b := range p.text {
		p.o.set(member, b.String())
	}
	return p.o
}

func (s *assembler) anthropic(e *object) {
	switch str(e, "type") {
	case "content_block_start":
		if o := obj(e, "content_block"); o != nil {
			s.part(e, "index").o = o
			s.keep()
		}
	case "content_block_delta":
		p, d := s.part(e, "index"), obj(e, "delta")
		if d == nil {
			return
		}
		switch str(d, "type") {
		case "text_delta":
			p.add("text", str(d, "text"))
		case "thinking_delta":
			p.add("thinking", str(d, "thinking"))
		case "signature_delta":
			p.add("signature", str(d, "signature"))
		case "compaction_delta":
			p.add("content", str(d, "content"))
		case "input_json_delta":
			p.input.WriteString(str(d, "partial_json"))
		case "citations_delta": // the rules leave citations out
		default:
			refuse("an unknown delta")
		}
	case "message_stop":
		s.done = true
	}
}

func (s *assembler) chat(e *object) {
	for _, c := range objects(list(e, "choices")) {
		p := s.part(c, "index")
		if str(c, "finish_reason") != "" { // some servers send an empty one with every chunk
			s.done = true
		}
		d := obj(c, "delta")
		if d == nil {
			continue
		}
		if d.get("audio") != nil {
			refuse("streamed audio")
		}
		for _, member := range []string{"content", "refusal", "reasoning_content", "reasoning"} {
			p.add(member, str(d, member))
		}
		for _, call := range objects(list(d, "tool_calls")) {
			s.call(p, call)
		}
		if old := obj(d, "function_call"); old != nil {
			s.call(p, &object{members: []member{{"function", old}}})
		}
	}
}

// call adds a piece of a tool call to a message. Some vendors leave the index
// out: then an id starts a call.
func (s *assembler) call(p *streamPart, c *object) {
	id, index := str(c, "id"), len(p.calls)
	if n := as[number](c.get("index")); n != "" {
		var err error
		if index, err = strconv.Atoi(string(n)); err != nil {
			wrongType()
		}
	} else if id == "" && index > 0 {
		index = p.calls[index-1].index
	}
	call := p.byCall[index]
	if call == nil {
		call = s.newPart(index)
		p.calls = append(p.calls, call)
		if p.byCall == nil {
			p.byCall = map[int]*streamPart{}
		}
		p.byCall[index] = call
	}
	if id != "" {
		call.o.set("id", id)
	}
	inner, key := innerOf(c)
	if inner == nil {
		return
	}
	call.o.set("type", key)
	if name := str(inner, "name"); name != "" {
		call.o.set("name", name)
	}
	for _, member := range []string{"arguments", "input"} {
		call.add(member, str(inner, member))
	}
}

func (s *assembler) responses(e *object) {
	switch str(e, "type") {
	case "response.output_item.done":
		if item := obj(e, "item"); item != nil {
			s.part(e, "output_index").o = item
			s.keep()
		}
	case "response.completed", "response.incomplete":
		s.done, s.complete = true, obj(e, "response")
		s.keep()
	case "response.failed", "error":
		refuse("a stream that failed")
	}
}

func (s *assembler) google(e *object) {
	for _, c := range loose(e.get("candidates")) {
		p := s.part(c, "index")
		switch either(c, "finishReason") {
		case nil, "", number("0"), "FINISH_REASON_UNSPECIFIED": // not finished
		default:
			s.done = true
		}
		if m := obj(c, "content"); m != nil {
			for _, piece := range loose(m.get("parts")) {
				s.piece(p, piece)
			}
		}
	}
}

// piece adds a part to a Google candidate. A text that goes on in the next
// event is one text.
func (s *assembler) piece(p *streamPart, o *object) {
	if n := len(p.pieces); n > 0 && o.get("text") != nil {
		last := p.pieces[n-1].(*streamPart)
		if last.o.get("text") != nil && boolean(last.o, "thought") == boolean(o, "thought") {
			last.add("text", str(o, "text"))
			return
		}
	}
	next := s.newPart(0)
	next.o = o
	s.keep()
	p.pieces = append(p.pieces, next)
}

// body is the response as it would be had it not been streamed.
func (s *assembler) body(format string) *object {
	var out []any
	name := "output"
	switch format {
	case FormatAnthropic:
		name = "content"
		for _, p := range s.sorted() {
			o := p.finish()
			if p.input.Len() > 0 {
				o.set("input", s.parse([]byte(p.input.String())))
				s.keep()
			}
			out = append(out, o)
		}
	case FormatOpenAI:
		name = "choices"
		for _, p := range s.sorted() {
			var calls []any
			for _, c := range p.calls {
				call := c.finish()
				kind := str(call, "type")
				if kind == "" {
					refuse("an unknown tool call")
				}
				whole := &object{members: []member{{"id", call.get("id")}, {"type", kind}}}
				whole.set(kind, call.without("id", "type"))
				calls = append(calls, whole)
			}
			p.finish().set("tool_calls", calls)
			out = append(out, &object{members: []member{{"message", p.o}}})
		}
	case FormatOpenAIResponses:
		for _, p := range s.sorted() {
			out = append(out, p.o)
		}
		if out == nil && s.complete != nil {
			return s.complete
		}
	case FormatGoogleAI:
		name = "candidates"
		for _, p := range s.sorted() {
			parts := make([]any, len(p.pieces))
			for i, piece := range p.pieces {
				parts[i] = piece.(*streamPart).finish()
			}
			content := &object{members: []member{{"parts", parts}}}
			out = append(out, &object{members: []member{{"content", content}}})
		}
	}
	return &object{members: []member{{name, out}}}
}
