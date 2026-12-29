package contextledger

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxDepth is how deeply a body may be nested.
const maxDepth = 512

// maxValues is how many values a body may have: each takes far more memory than
// the shortest one takes in the body.
const maxValues = 1_000_000

// The JSON values of a body: nil, bool, number, string, []any and *object.
// encoding/json keeps neither the order of members nor numbers as written.

// number is a JSON number as written.
type number string

type member struct {
	key   string
	value any
}

// object is a JSON object in the order it was sent.
type object struct {
	members []member
	index   map[string]int // of large objects
}

const indexedObject = 16

func (o *object) find(key string) int {
	if o.index != nil {
		if i, ok := o.index[key]; ok {
			return i
		}
		return -1
	}
	return slices.IndexFunc(o.members, func(m member) bool { return m.key == key })
}

// get returns the member, nil when it is absent or null.
func (o *object) get(key string) any {
	if i := o.find(key); i >= 0 {
		return o.members[i].value
	}
	return nil
}

// set adds a member. A repeated key keeps its first place.
func (o *object) set(key string, v any) {
	if i := o.find(key); i >= 0 {
		o.members[i].value = v
		return
	}
	o.members = append(o.members, member{key, v})
	switch {
	case o.index != nil:
		o.index[key] = len(o.members) - 1
	case len(o.members) == indexedObject:
		o.index = make(map[string]int, 2*indexedObject)
		for i, m := range o.members {
			o.index[m.key] = i
		}
	}
}

// without returns o without the members named.
func (o *object) without(names ...string) *object {
	if !slices.ContainsFunc(o.members, func(m member) bool { return slices.Contains(names, m.key) }) {
		return o
	}
	out := &object{members: make([]member, 0, len(o.members))}
	for _, m := range o.members {
		if !slices.Contains(names, m.key) {
			out.set(m.key, m.value)
		}
	}
	return out
}

// with returns a copy of o with another value for a member it has.
func (o *object) with(key string, v any) *object {
	out := &object{members: slices.Clone(o.members), index: maps.Clone(o.index)}
	out.members[o.find(key)].value = v
	return out
}

// parseJSON parses a body. It fails with refuse.
func parseJSON(body []byte) any {
	v, _ := parseValues(body)
	return v
}

// parseValues is parseJSON, and tells how many values the body has.
func parseValues(body []byte) (v any, values int) {
	if !utf8.Valid(body) {
		refuse("not valid UTF-8")
	}
	p := &jsonParser{s: string(body)}
	v = p.value(1)
	p.space()
	if p.i != len(p.s) {
		p.fail()
	}
	return v, p.values
}

type jsonParser struct {
	s      string
	i      int
	values int
}

func (p *jsonParser) fail() { refuse("not JSON") }

// peek is the next byte, 0 at the end.
func (p *jsonParser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *jsonParser) space() {
	for p.i < len(p.s) && strings.IndexByte(" \t\n\r", p.s[p.i]) >= 0 {
		p.i++
	}
}

func (p *jsonParser) accept(c byte) bool {
	p.space()
	if p.peek() != c {
		return false
	}
	p.i++
	return true
}

func (p *jsonParser) expect(c byte) {
	if !p.accept(c) {
		p.fail()
	}
}

var literals = [...]member{{"null", nil}, {"true", true}, {"false", false}}

func (p *jsonParser) value(depth int) any {
	if p.values++; p.values > maxValues {
		panic(tooLarge)
	}
	p.space()
	switch c := p.peek(); {
	case c == '{' || c == '[':
		if depth > maxDepth {
			refuse("nested too deeply")
		}
		p.i++
		if c == '{' {
			return p.object(depth)
		}
		return p.array(depth)
	case c == '"':
		return p.str()
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	}
	for _, l := range literals {
		if strings.HasPrefix(p.s[p.i:], l.key) {
			p.i += len(l.key)
			return l.value
		}
	}
	p.fail()
	return nil
}

func (p *jsonParser) object(depth int) any {
	o := &object{}
	if p.accept('}') {
		return o
	}
	for {
		if p.space(); p.peek() != '"' {
			p.fail()
		}
		key := p.str()
		p.expect(':')
		o.set(key, p.value(depth+1))
		if p.accept('}') {
			return o
		}
		p.expect(',')
	}
}

func (p *jsonParser) array(depth int) any {
	a := []any{}
	if p.accept(']') {
		return a
	}
	for {
		a = append(a, p.value(depth+1))
		if p.accept(']') {
			return a
		}
		p.expect(',')
	}
}

func (p *jsonParser) number() any {
	start := p.i
	digits := func() {
		from := p.i
		for c := p.peek(); c >= '0' && c <= '9'; c = p.peek() {
			p.i++
		}
		if p.i == from {
			p.fail()
		}
	}
	if p.peek() == '-' {
		p.i++
	}
	if p.peek() == '0' {
		p.i++ // no digit may follow; the caller finds it
	} else {
		digits()
	}
	if p.peek() == '.' {
		p.i++
		digits()
	}
	if c := p.peek(); c == 'e' || c == 'E' {
		p.i++
		if c = p.peek(); c == '+' || c == '-' {
			p.i++
		}
		digits()
	}
	return number(p.s[start:p.i])
}

// str parses a string; p is at its opening quote. A lone surrogate becomes
// U+FFFD.
func (p *jsonParser) str() string {
	p.i++
	var out strings.Builder
	for start := p.i; ; {
		if p.i >= len(p.s) || p.s[p.i] < ' ' {
			p.fail()
		}
		switch p.s[p.i] {
		case '"':
			chunk := p.s[start:p.i]
			p.i++
			if out.Len() == 0 {
				return chunk
			}
			out.WriteString(chunk)
			return out.String()
		case '\\':
			out.WriteString(p.s[start:p.i])
			p.i++
			c := p.peek()
			p.i++
			if c == 'u' {
				r := p.hex4()
				if utf16.IsSurrogate(r) {
					low := rune(0)
					if at := p.i; strings.HasPrefix(p.s[p.i:], `\u`) {
						p.i += 2
						if low = p.hex4(); utf16.DecodeRune(r, low) == utf8.RuneError {
							p.i = at // not a pair; read it by itself
						}
					}
					r = utf16.DecodeRune(r, low)
				}
				out.WriteRune(r)
			} else if at := strings.IndexByte(`"\/bfnrt`, c); at >= 0 {
				out.WriteByte("\"\\/\b\f\n\r\t"[at])
			} else {
				p.fail()
			}
			start = p.i
		default:
			p.i++
		}
	}
}

func (p *jsonParser) hex4() (r rune) {
	if p.i+4 > len(p.s) {
		p.fail()
	}
	for _, c := range []byte(p.s[p.i : p.i+4]) {
		switch {
		case c >= '0' && c <= '9':
			r = r<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			r = r<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			r = r<<4 | rune(c-'A'+10)
		default:
			p.fail()
		}
	}
	p.i += 4
	return r
}

// canonical is v in canonical JSON.
func canonical(v any) string { return string(appendJSON(nil, v, false)) }

// appendJSON appends v in canonical JSON; asSent keeps the order of members.
func appendJSON(b []byte, v any, asSent bool) []byte {
	switch v := v.(type) {
	case nil:
		return append(b, "null"...)
	case bool:
		if v {
			return append(b, "true"...)
		}
		return append(b, "false"...)
	case number:
		return append(b, v...)
	case string:
		return appendString(b, v)
	case []any:
		b = append(b, '[')
		for i, e := range v {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendJSON(b, e, asSent)
		}
		return append(b, ']')
	case *object:
		members := v.members
		if !asSent {
			members = slices.Clone(members)
			slices.SortFunc(members, func(a, b member) int { return strings.Compare(a.key, b.key) })
		}
		b = append(b, '{')
		for i, m := range members {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(appendString(b, m.key), ':')
			b = appendJSON(b, m.value, asSent)
		}
		return append(b, '}')
	}
	panic("contextledger: not a JSON value")
}

func appendString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= ' ' && c != '"' && c != '\\' {
			continue
		}
		b = append(b, s[start:i]...)
		start = i + 1
		if at := strings.IndexByte("\"\\\b\f\n\r\t", c); at >= 0 {
			b = append(b, '\\', `"\bfnrt`[at])
		} else {
			b = append(b, `\u00`...)
			b = append(b, hex[c>>4], hex[c&15])
		}
	}
	return append(append(b, s[start:]...), '"')
}
