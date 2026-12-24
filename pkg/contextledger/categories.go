package contextledger

// CategoryID is the number of a category of context. A number means the same
// category in every taxonomy version and is never used again; versions differ
// in which categories they have and how they describe them.
type CategoryID int16

// FirstCustomCategory is the lowest id of a category an administrator adds;
// those below it are Studio's.
const FirstCustomCategory CategoryID = 1000

// CategoryNone is no category: the rows of a rollup that count calls.
const CategoryNone CategoryID = 0

// The categories of the starter coding taxonomy. They describe content;
// reads from and writes to the vendor's cache are counted beside them.
const (
	CategorySystemPrompt   CategoryID = 1
	CategoryInstructions   CategoryID = 2
	CategorySkills         CategoryID = 3
	CategoryToolDefs       CategoryID = 4
	CategoryMCPToolDefs    CategoryID = 5
	CategoryClientMeta     CategoryID = 6
	CategoryUserInput      CategoryID = 20
	CategoryAttachment     CategoryID = 21
	CategoryHarnessContext CategoryID = 22
	CategoryCompaction     CategoryID = 23
	CategoryToolResult     CategoryID = 40
	CategoryFileRead       CategoryID = 41
	CategoryFileEdit       CategoryID = 42
	CategorySearch         CategoryID = 43
	CategoryShell          CategoryID = 44
	CategoryWeb            CategoryID = 45
	CategoryMCPResult      CategoryID = 46
	CategorySubagent       CategoryID = 47
	CategoryToolCall       CategoryID = 60
	CategoryAnswer         CategoryID = 61
	CategoryReasoning      CategoryID = 62
	CategoryUnclassified   CategoryID = 90
	CategoryPrivacy        CategoryID = 91
	CategoryNotAttempted   CategoryID = 92
)

// Category is a category of a taxonomy version.
type Category struct {
	ID CategoryID
	// Key is its stable name; a dot separates it from its parent's.
	Key         string
	Name        string
	Description string
	Parent      CategoryID // 0 for none
}

// StarterTaxonomy is the slug of the taxonomy Studio ships.
const StarterTaxonomy = "coding"

// StarterCategories are the categories of version 1 of the starter taxonomy.
// A released version is never edited; a change is a new version.
var StarterCategories = []Category{
	{CategorySystemPrompt, "system_prompt", "System prompt", "The harness's own instructions to the model.", 0},
	{CategoryInstructions, "instructions", "Instruction files", "Project and user instruction files, such as CLAUDE.md or AGENTS.md.", 0},
	{CategorySkills, "skills", "Skills", "Descriptions and contents of skills.", 0},
	{CategoryToolDefs, "tool_definitions", "Tool definitions", "Definitions of the harness's own tools.", 0},
	{CategoryMCPToolDefs, "tool_definitions.mcp", "MCP tool definitions", "Definitions of tools from MCP servers.", CategoryToolDefs},
	{CategoryClientMeta, "client_metadata", "Client metadata", "Data the harness adds to the prompt for the vendor, not for the model.", 0},
	{CategoryUserInput, "user_input", "User input", "What the user wrote.", 0},
	{CategoryAttachment, "user_input.attachment", "Attachments", "Images and documents in the conversation.", CategoryUserInput},
	{CategoryHarnessContext, "harness_context", "Harness context", "Context the harness adds to the conversation, such as reminders and environment details.", 0},
	{CategoryCompaction, "compaction_summary", "Compaction summary", "A summary that replaced earlier messages.", 0},
	{CategoryToolResult, "tool_result", "Tool results", "Results of tools that fit no other category.", 0},
	{CategoryFileRead, "tool_result.file_read", "File contents", "Files the agent read.", CategoryToolResult},
	{CategoryFileEdit, "tool_result.file_edit", "File edits", "Results of writing or editing files.", CategoryToolResult},
	{CategorySearch, "tool_result.search", "Search results", "Results of searching file names or contents.", CategoryToolResult},
	{CategoryShell, "tool_result.shell", "Command output", "Output of shell commands.", CategoryToolResult},
	{CategoryWeb, "tool_result.web", "Web content", "Web pages and web search results.", CategoryToolResult},
	{CategoryMCPResult, "tool_result.mcp", "MCP results", "Results of tools from MCP servers.", CategoryToolResult},
	{CategorySubagent, "tool_result.subagent", "Sub-agent results", "What a sub-agent reported back.", CategoryToolResult},
	{CategoryToolCall, "tool_call", "Tool calls", "The model's calls to tools, with their arguments.", 0},
	{CategoryAnswer, "answer", "Answers", "Text the model wrote.", 0},
	{CategoryReasoning, "reasoning", "Reasoning", "The model's reasoning.", 0},
	{CategoryUnclassified, "unclassified", "Unclassified", "Content that no rule, known fingerprint or model placed.", 0},
	{CategoryPrivacy, "unclassified.privacy", "Unclassified (privacy)", "Content not sent to the classifier because its privacy score is higher than the classifier's.", CategoryUnclassified},
	{CategoryNotAttempted, "unclassified.not_attempted", "Unclassified (not attempted)", "Content not sent to the classifier because it was busy, unavailable or sampling.", CategoryUnclassified},
}

// Unplaced are the starter categories of content that nothing placed:
// CategoryUnclassified and those below it.
var Unplaced = func() (out []Category) {
	unplaced := map[CategoryID]bool{CategoryUnclassified: true}
	for _, c := range StarterCategories { // a parent comes before those below it
		if unplaced[c.ID] || unplaced[c.Parent] {
			unplaced[c.ID] = true
			out = append(out, c)
		}
	}
	return out
}()
