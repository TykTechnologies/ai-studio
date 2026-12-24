package contextledger

import "strings"

// Rule is the first tier of classification: it places a block by its kind, its
// tool and the marks harnesses put around the texts they add. tool is the name
// of the tool a KindToolResult belongs to, "" when it is not known. ok is
// false for a block the rules can't place.
//
// A new harness or tool needs an entry in the tables below; categories already
// stored keep the taxonomy version they were made with.
func Rule(part Part, b Block, tool string) (c CategoryID, ok bool) {
	switch b.Kind {
	case KindToolDef:
		if isMCP(b.Name) {
			return CategoryMCPToolDefs, true
		}
		return CategoryToolDefs, true
	case KindClientMeta:
		return CategoryClientMeta, true
	case KindToolCall:
		return CategoryToolCall, true
	case KindReasoning:
		return CategoryReasoning, true
	case KindToolResult:
		return toolRule(tool)
	case KindText:
		return textRule(part, b), true
	case KindOther:
		c, ok = otherKinds[b.Name]
		return c, ok
	}
	return 0, false
}

var otherKinds = map[string]CategoryID{
	"refusal": CategoryAnswer, "compaction": CategoryCompaction,
	"image": CategoryAttachment, "document": CategoryAttachment, "image_url": CategoryAttachment,
	"input_audio": CategoryAttachment, "file": CategoryAttachment, "input_image": CategoryAttachment,
	"input_file": CategoryAttachment, "container_upload": CategoryAttachment,
	"inlineData": CategoryAttachment, "inline_data": CategoryAttachment,
	"fileData": CategoryAttachment, "file_data": CategoryAttachment,
}

// isMCP tells an MCP server's tool by its name: mcp__<server>__<tool> (Claude
// Code, Codex), mcp_<server>_<tool> (Gemini CLI), <server>__<tool> (Goose), or
// the type of a server the vendor connects to.
func isMCP(name string) bool {
	return name == "mcp" || strings.HasPrefix(name, "mcp_") || strings.Index(name, "__") > 0
}

// MCPServer is the MCP server in a tool's name, "" for a tool that is none's.
func MCPServer(tool string) string {
	if !isMCP(tool) {
		return ""
	}
	name, end := tool, "__"
	if rest, ok := strings.CutPrefix(tool, "mcp__"); ok {
		name = rest
	} else if rest, ok := strings.CutPrefix(tool, "mcp_"); ok {
		name, end = rest, "_"
	}
	server, _, _ := strings.Cut(name, end)
	server, _, _ = strings.Cut(server, "/") // a namespace: mcp__<server>/<tool>
	if server == "" {
		return tool
	}
	return server
}

func toolRule(tool string) (CategoryID, bool) {
	if tool == "" {
		return 0, false
	}
	if isMCP(tool) {
		return CategoryMCPResult, true
	}
	if c := toolCategories[strings.ToLower(tool[strings.LastIndexByte(tool, '/')+1:])]; c != 0 {
		return c, true
	}
	return CategoryToolResult, true
}

// toolCategories are the harnesses' own tools and those the vendors run, in
// lower case and without a namespace.
var toolCategories = func() map[string]CategoryID {
	out := map[string]CategoryID{}
	for c, names := range map[CategoryID]string{
		CategoryFileRead: "read view notebookread read_file read_many_files view_image read_image view_file",
		CategoryFileEdit: "write edit multiedit notebookedit create patch apply_patch apply_patch_call write_file replace edit_file " +
			"str_replace_editor str_replace_based_edit_tool text_editor_code_execution",
		CategorySearch: "grep glob ls list rg tree find list_directory search_file_content grep_search file_search file_search_call",
		CategoryShell: "bash bashoutput killshell shell shell_call shell_command local_shell local_shell_call exec exec_command write_stdin " +
			"run_shell_command read_bash write_bash stop_bash list_bash powershell code_execution bash_code_execution code_interpreter_call",
		CategoryWeb:      "webfetch websearch web_fetch web_search web_search_call google_web_search",
		CategorySubagent: "agent task subagent delegate spawn_agent wait_agent send_input read_agent taskoutput",
		CategorySkills:   "skill load_skill activate_skill",
		CategoryToolDefs: "toolsearch tool_search",
	} {
		for _, name := range strings.Fields(names) {
			out[name] = c
		}
	}
	return out
}()

// textMarks are the starts of texts a harness adds. A text that starts with a
// tag counts only when it ends with it too: some harnesses put a tag before
// what the user wrote.
var textMarks = []struct {
	start string
	c     CategoryID
}{
	{"<skills_instructions>", CategorySkills},
	{"Base directory for this skill:", CategorySkills},
	{"# AGENTS.md instructions for ", CategoryInstructions},
	{"<user_instructions>", CategoryInstructions},
	{"Instructions from: ", CategoryInstructions},                                                       // OpenCode
	{"This session is being continued from a previous conversation", CategoryCompaction},                // Claude Code
	{"Another language model started to solve this problem and produced a summary", CategoryCompaction}, // Codex
	{"# Conversation Summary\n\n## User Intent", CategoryCompaction},                                    // Goose
	{"CRITICAL: Respond with TEXT ONLY. Do NOT call any tools.", CategoryHarnessContext},                // Claude Code asks for a summary
	{"You are performing a CONTEXT CHECKPOINT COMPACTION.", CategoryHarnessContext},                     // Codex
	{"This conversation is being compacted to free up context.", CategoryHarnessContext},                // Goose
	{"[SUGGESTION MODE:", CategoryHarnessContext},                                                       // Claude Code
	{"<subagent_notification>", CategorySubagent},                                                       // Codex
	{"<background-result ", CategorySubagent},                                                           // OpenCode
	{"<environment_context>", CategoryHarnessContext},
	{"<environment_details>", CategoryHarnessContext},
	{"<turn-context>", CategoryHarnessContext},
	{"<system_reminder>", CategoryHarnessContext},
	{"<task-notification>", CategoryHarnessContext},
	{"<local-command-caveat>", CategoryHarnessContext},
	{"<local-command-stdout>", CategoryHarnessContext},
}

func textRule(part Part, b Block) CategoryID {
	if part == PartOutput || b.Role == RoleAssistant {
		return CategoryAnswer
	}
	text := strings.TrimSpace(b.Body)
	if inner, ok := strings.CutPrefix(text, "<system-reminder>"); ok && strings.HasSuffix(inner, "</system-reminder>") {
		return reminderRule(inner)
	}
	for _, m := range textMarks {
		if strings.HasPrefix(text, m.start) && (m.start[0] != '<' || closes(text, m.start)) {
			return m.c
		}
	}
	switch {
	case b.Role == RoleUser:
		return CategoryUserInput
	case part == PartStatic:
		return CategorySystemPrompt
	}
	return reminderRule(text) // a system message in the conversation
}

// closes reports whether text ends with the end of the tag start opens.
func closes(text, start string) bool {
	return strings.HasSuffix(text, "</"+strings.TrimRight(start[1:], "> ")+">")
}

// reminderRule places what a harness tells the model between the messages.
func reminderRule(text string) CategoryID {
	switch {
	case strings.Contains(text, "Codebase and user instructions are shown below"):
		return CategoryInstructions
	case strings.Contains(text, "The following skills are available"):
		return CategorySkills
	}
	return CategoryHarnessContext
}
