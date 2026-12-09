package chat_session

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/gosimple/slug"
)

// Tool names the model sees.
//
// The model calls an operation by name alone, so two tools in one chat that
// both have, say, a "list" operation must not both be offered as "list":
// dispatch would reach either of them, and some vendors reject duplicate
// function names outright. An operation keeps its own name while it is the
// only one with that name in the chat; when several tools share it, each is
// offered as <tool-slug>_<operation> instead. exposedOperations maps every
// offered name back to its tool and the operation's real id, which is what
// the tool is called with.

// maxFunctionNameLen is the longest function name the vendors accept.
const maxFunctionNameLen = 64

var invalidFunctionNameChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// toolOperation is the tool (its key in the session's tool map) and the
// operation an offered name stands for.
type toolOperation struct {
	key       string
	tool      models.Tool
	operation string
}

// toolOperationNames is the operation names a tool gives the model.
func toolOperationNames(t models.Tool) []string {
	if t.ToolType == models.ToolTypeClient {
		return []string{t.ClientOperation()}
	}
	var names []string
	for _, op := range t.GetOperations() {
		if op = strings.TrimSpace(op); op != "" {
			names = append(names, op)
		}
	}
	return names
}

// exposedOperations maps each name the model is offered to the tool and
// operation it calls. The result depends only on the tools, not on the order
// they were added in. A tool stored under several keys is offered once.
// Two tools with the same name are still two tools.
func exposedOperations(tools map[string]models.Tool) map[string]toolOperation {
	keys := make([]string, 0, len(tools))
	for k := range tools {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var ops []toolOperation
	seenTools := map[string]bool{}
	users := map[string]map[string]bool{} // operation -> tools offering it
	for _, k := range keys {
		t := tools[k]
		id := toolIdentity(t)
		if seenTools[id] {
			continue
		}
		seenTools[id] = true
		seenOps := map[string]bool{}
		for _, op := range toolOperationNames(t) {
			if seenOps[op] {
				continue
			}
			seenOps[op] = true
			ops = append(ops, toolOperation{key: k, tool: t, operation: op})
			if users[op] == nil {
				users[op] = map[string]bool{}
			}
			users[op][id] = true
		}
	}

	out := make(map[string]toolOperation, len(ops))
	// Unique operations keep their names first, so a prefixed name can never
	// take one of them.
	for _, o := range ops {
		if len(users[o.operation]) == 1 {
			out[o.operation] = o
		}
	}
	for _, o := range ops {
		if len(users[o.operation]) == 1 {
			continue
		}
		name := functionName(toolSlug(o.tool) + "_" + o.operation)
		if _, taken := out[name]; taken {
			name = functionName(name + "_" + shortHash(o.key+"\x00"+o.operation))
		}
		out[name] = o
	}
	return out
}

// exposedNames inverts exposedOperations: tool key and operation to name.
func exposedNames(exposed map[string]toolOperation) map[[2]string]string {
	out := make(map[[2]string]string, len(exposed))
	for name, o := range exposed {
		out[[2]string{o.key, o.operation}] = name
	}
	return out
}

// toolIdentity tells tools apart: by ID, as names need not be unique, and by
// name for a tool not yet stored.
func toolIdentity(t models.Tool) string {
	if t.ID != 0 {
		return "id:" + strconv.FormatUint(uint64(t.ID), 10)
	}
	return "name:" + t.Name
}

func toolSlug(t models.Tool) string {
	if t.Slug != "" {
		return t.Slug
	}
	return slug.Make(t.Name)
}

// functionName makes s a valid function name: [A-Za-z0-9_-], at most 64
// characters, a long one cut short and ended with a hash of the whole.
func functionName(s string) string {
	s = invalidFunctionNameChars.ReplaceAllString(s, "_")
	if len(s) <= maxFunctionNameLen {
		return s
	}
	h := shortHash(s)
	return s[:maxFunctionNameLen-len(h)-1] + "_" + h
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}
