package proxy

type jsonMember byte

const (
	otherMember jsonMember = iota
	textMember             // its string is the model's text
	argsMember             // a tool call's arguments: every string in it is
	echoMember             // what the caller sent, or text given a second time
)

// jsonMembers are the members that matter in a vendor's answer, whatever its
// format. Any other is not counted: logprobs, embeddings, images in base64.
var jsonMembers = map[string]jsonMember{
	"content": textMember, "text": textMember, "refusal": textMember, "response": textMember,
	"thinking": textMember, "reasoning": textMember, "reasoning_content": textMember,
	"completion": textMember, "generation": textMember, "outputText": textMember, "generated_text": textMember,
	"arguments": argsMember, "args": argsMember, "input": argsMember,
	"tools": echoMember, "format": echoMember, "reasoning_details": echoMember,
}

const maxMemberName = 20 // more than any of them has

// textCounter adds up the size of the model's text in a JSON answer, or in one
// JSON object after the other, as it is read. It needs no end, so it can tell
// what to charge for an answer whose client left.
type textCounter struct {
	n int

	inString, escaped, counts bool
	name                      []byte     // the last string, which may be a name
	member                    jsonMember // the one whose value comes next
	depth                     int
	closed                    bool // the outermost value has ended
	args, echo                int  // the depth such a member started at, 0 outside
}

func (c *textCounter) read(b []byte) {
	for _, ch := range b {
		if c.inString {
			switch {
			case c.escaped:
				c.escaped = false
			case ch == '\\':
				c.escaped = true
				continue
			case ch == '"':
				c.inString = false
				continue
			}
			if c.counts {
				c.n++
			}
			if len(c.name) < maxMemberName {
				c.name = append(c.name, ch)
			}
			continue
		}
		switch ch {
		case '"':
			c.inString, c.name = true, c.name[:0]
			c.counts = c.echo == 0 && (c.args > 0 || c.member == textMember || c.member == argsMember)
		case ':':
			c.member = jsonMembers[string(c.name)]
		case ',':
			c.member = otherMember
		case '{', '[':
			c.depth++
			c.closed = false
			if c.args == 0 && c.echo == 0 {
				switch c.member {
				case argsMember:
					c.args = c.depth
				case echoMember:
					c.echo = c.depth
				}
			}
			c.member = otherMember
		case '}', ']':
			if c.args == c.depth {
				c.args = 0
			}
			if c.echo == c.depth {
				c.echo = 0
			}
			c.depth--
			c.closed = c.depth == 0
			c.member = otherMember
		}
	}
}
