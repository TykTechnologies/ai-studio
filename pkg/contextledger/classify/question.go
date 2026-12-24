package classify

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
)

// QuestionName is the name of the question Question returns.
const QuestionName = "category"

// Question is what a decision model is asked about a block of content: which
// of the categories it is. The answer is a category's key.
func Question(categories []contextledger.Category) decisions.Question {
	q := decisions.Question{Type: decisions.TypeChoice, Name: QuestionName,
		Instructions: "The input is one piece of the context a coding agent sent to a model. Choose the category that describes it best. " +
			"When a category and a part of it both fit, choose the part."}
	names := map[contextledger.CategoryID]string{}
	for _, c := range categories {
		names[c.ID] = c.Name
	}
	for _, c := range categories {
		text := c.Name
		if parent, ok := names[c.Parent]; ok && c.Parent != 0 {
			text += " (part of " + parent + ")"
		}
		if c.Description != "" {
			text += ": " + c.Description
		}
		q.Choices = append(q.Choices, decisions.Choice{Value: c.Key, Description: text})
	}
	return q
}

// What is sent of a block's text: its start and its end.
const (
	textStart = 3 << 10
	textEnd   = 1 << 10
	toolName  = 128
	// MaxText is about the most that is sent of a block, in bytes.
	MaxText = textStart + textEnd
)

// textOf is what may be sent of a block, "" for nothing: only what its format
// says is text, so that no attachment is sent, whatever its type. Of a tool
// definition that is the description, and of a tool result the text elements.
func textOf(b *capture.Block) string {
	body := b.Content.Body
	switch b.Kind {
	case contextledger.KindText, contextledger.KindToolResult:
		if b.Content.Form == contextledger.FormText || b.Content.Form == contextledger.FormErrorText {
			return body
		}
	case contextledger.KindToolDef:
		type described struct{ Description string }
		var def struct {
			described
			Function, Custom described // the chat format
		}
		if json.Unmarshal([]byte(body), &def) != nil {
			return ""
		}
		return def.Description + def.Function.Description + def.Custom.Description
	}
	if b.Kind != contextledger.KindToolResult {
		return ""
	}
	if !strings.HasPrefix(body, "{") {
		return elementsText([]byte(body))
	}
	// Gemini's: these two are the text a function returns.
	var answer struct {
		Response struct{ Output, Error json.RawMessage }
	}
	if json.Unmarshal([]byte(body), &answer) != nil {
		return ""
	}
	return elementsText(answer.Response.Output) + elementsText(answer.Response.Error)
}

// elementsText is the text of a JSON string, or of the text elements in a list.
func elementsText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var elements []struct {
		Type string
		Text json.RawMessage
	}
	if json.Unmarshal(content, &elements) != nil {
		return ""
	}
	var texts []string
	for _, e := range elements {
		if contextledger.IsText(e.Type) && json.Unmarshal(e.Text, &text) == nil && text != "" {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n")
}

// input is what the classifier is shown of a block with this text, as a JSON
// object in a string: the text is a client's, so it goes in as data, and the
// question stays apart from it. It says nothing of who sent the block.
func input(b *capture.Block, text string) json.RawMessage {
	in := struct {
		Kind string `json:"kind"`
		Role string `json:"role,omitempty"`
		Tool string `json:"tool,omitempty"`
		Text string `json:"text"`
	}{b.Kind.String(), b.Role.String(), cut(b.Tool, toolName), text}
	if len(in.Text) > MaxText {
		end := in.Text[len(in.Text)-textEnd:]
		for len(end) > 0 && !utf8.RuneStart(end[0]) {
			end = end[1:]
		}
		in.Text = cut(in.Text, textStart) + "\n[...]\n" + end
	}
	object, _ := json.Marshal(in) // strings only
	out, _ := json.Marshal(string(object))
	return out
}

// cut is the start of s, at most n bytes, without half a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n])
}
