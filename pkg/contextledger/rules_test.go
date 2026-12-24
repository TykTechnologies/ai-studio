package contextledger

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRule(t *testing.T) {
	text := func(role Role, body string) Block {
		return Block{Kind: KindText, Role: role, Form: FormText, Body: body}
	}
	for _, c := range []struct {
		name string
		part Part
		b    Block
		tool string
		want CategoryID
	}{
		{"tool", PartStatic, Block{Kind: KindToolDef, Name: "Read"}, "", CategoryToolDefs},
		{"MCP tool, Claude Code", PartStatic, Block{Kind: KindToolDef, Name: "mcp__jira__search"}, "", CategoryMCPToolDefs},
		{"MCP tool, Goose", PartStatic, Block{Kind: KindToolDef, Name: "jira__search"}, "", CategoryMCPToolDefs},
		{"MCP tool in a namespace", PartStatic, Block{Kind: KindToolDef, Name: "mcp__jira/search"}, "", CategoryMCPToolDefs},
		{"private tool", PartStatic, Block{Kind: KindToolDef, Name: "__run"}, "", CategoryToolDefs},
		{"billing header", PartStatic, Block{Kind: KindClientMeta, Role: RoleSystem}, "", CategoryClientMeta},
		{"system prompt", PartStatic, text(RoleSystem, "You are an agent."), "", CategorySystemPrompt},
		{"developer prompt", PartStatic, text(RoleDeveloper, "You are Codex."), "", CategorySystemPrompt},
		{"skills, Codex", PartStatic, text(RoleDeveloper, "<skills_instructions>\n## Skills\n</skills_instructions>"), "", CategorySkills},
		{"instructions, OpenCode", PartStatic, text(RoleSystem, "Instructions from: /w/AGENTS.md\nBe brief."), "", CategoryInstructions},
		{"instructions, Codex", PartInput, text(RoleUser, "# AGENTS.md instructions for /w\n\n<INSTRUCTIONS>\nBe brief.\n</INSTRUCTIONS>"), "", CategoryInstructions},
		{"instructions, Claude Code", PartInput, text(RoleUser, "<system-reminder>\nCodebase and user instructions are shown below. Be sure to adhere to them.\n</system-reminder>\n"), "", CategoryInstructions},
		{"skills, Claude Code", PartInput, text(RoleUser, "<system-reminder>\nThe following skills are available for use with the Skill tool:\n</system-reminder>"), "", CategorySkills},
		{"reminder", PartInput, text(RoleUser, "<system-reminder>\nThe file was changed.\n</system-reminder>"), "", CategoryHarnessContext},
		{"system message between messages", PartInput, text(RoleSystem, "# Environment\n - Platform: linux"), "", CategoryHarnessContext},
		{"environment", PartInput, text(RoleUser, "<environment_context>\n<cwd>/w</cwd>\n</environment_context>"), "", CategoryHarnessContext},
		{"compaction", PartInput, text(RoleUser, "This session is being continued from a previous conversation that ran out of context."), "", CategoryCompaction},
		{"compacted by the vendor", PartInput, Block{Kind: KindOther, Role: RoleAssistant, Name: "compaction"}, "", CategoryCompaction},
		{"sub-agent's report", PartInput, text(RoleUser, `<background-result kind="subagent" state="completed">done</background-result>`), "", CategorySubagent},
		{"user", PartInput, text(RoleUser, "Fix the test."), "", CategoryUserInput},
		{"user after a harness's tag", PartInput, text(RoleUser, "<system-reminder>\nIt is late.\n</system-reminder>\nFix the test."), "", CategoryUserInput},
		{"user after a known tag", PartInput, text(RoleUser, "<environment_context></environment_context> what is this?"), "", CategoryUserInput},
		{"image", PartInput, Block{Kind: KindOther, Role: RoleUser, Name: "image"}, "", CategoryAttachment},
		{"answer", PartOutput, text(RoleAssistant, "Done."), "", CategoryAnswer},
		{"answer that comes back", PartInput, text(RoleAssistant, "# AGENTS.md instructions for you"), "", CategoryAnswer},
		{"tool call", PartOutput, Block{Kind: KindToolCall, Name: "mcp__jira__search"}, "", CategoryToolCall},
		{"reasoning", PartOutput, Block{Kind: KindReasoning}, "", CategoryReasoning},
		{"file", PartInput, Block{Kind: KindToolResult}, "Read", CategoryFileRead},
		{"command", PartInput, Block{Kind: KindToolResult}, "functions/exec_command", CategoryShell},
		{"MCP result", PartInput, Block{Kind: KindToolResult}, "mcp__fs__read", CategoryMCPResult},
		{"other tool", PartInput, Block{Kind: KindToolResult}, "deploy", CategoryToolResult},
	} {
		got, ok := Rule(c.part, c.b, c.tool)
		assert.True(t, ok, c.name)
		assert.Equal(t, c.want, got, c.name)
	}
	for _, b := range []Block{{Kind: KindToolResult}, {Kind: KindOther, Name: "hologram"}} {
		_, ok := Rule(PartInput, b, "")
		assert.False(t, ok, "%s %s", b.Kind, b.Name)
	}
	for tool := range toolCategories {
		assert.False(t, isMCP(tool), tool)
	}
}

func TestSplitCache(t *testing.T) {
	assert.Equal(t, []CacheSplit{{Read: 10}, {Read: 5, Write: 7, Uncached: 0}, {}, {Write: 1, Uncached: 7}},
		SplitCache(nil, []int64{10, 12, 0, 8}, 15, 8))
	for range 1000 {
		tokens, total := make([]int64, rand.IntN(6)), int64(0)
		for i := range tokens {
			tokens[i] = rand.Int64N(100)
			total += tokens[i]
		}
		read := rand.Int64N(total + 1)
		write := rand.Int64N(total - read + 1)
		var sum CacheSplit
		for i, s := range SplitCache(nil, tokens, read, write) {
			assert.Equal(t, tokens[i], s.Read+s.Write+s.Uncached)
			sum.Read, sum.Write, sum.Uncached = sum.Read+s.Read, sum.Write+s.Write, sum.Uncached+s.Uncached
		}
		assert.Equal(t, CacheSplit{read, write, total - read - write}, sum)
	}
}

func TestMCPServer(t *testing.T) {
	for tool, server := range map[string]string{
		"mcp__jira__search": "jira", "mcp__my_db__run_query": "my_db", "mcp__jira/search": "jira",
		"mcp_jira_search": "jira", "jira__search": "jira", "mcp": "mcp", "mcp__": "mcp__",
		"Read": "", "read_file": "", "__x": "", "": "",
	} {
		assert.Equal(t, server, MCPServer(tool), tool)
	}
}
