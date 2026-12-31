package proxy

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// viewOf is the script view of body, and the messages as scripts get them.
func viewOf(t *testing.T, p *Proxy, format, path, body string) (*scriptMessages, []string, []map[string]interface{}) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	base, _ := p.messageExtractorRegistry.Extract(format, r, []byte(body))
	v := p.readScriptMessages(r, format, []byte(body), base)
	var texts []string
	var out []map[string]interface{}
	for _, m := range v.messages {
		texts = append(texts, scriptRoleName(m.role)+": "+m.text)
		out = append(out, map[string]interface{}{"role": scriptRoleName(m.role), "content": m.text})
	}
	return v, texts, out
}

// scriptViews lists what scripts see in each shape of body. Replacing SECRET
// in the messages must replace it in the body and change nothing else.
var scriptViews = []struct {
	name, format, path, body string
	want                     []string
	complete                 bool
}{
	// Plain requests.
	{"openai", "openai", "/v1/chat/completions", `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"text","text":"a SECRET"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA"}}]},{"role":"assistant","content":"ok"}]}`,
		[]string{"system: s", "user: a SECRET", "assistant: ok"}, true},
	{"anthropic", "anthropic", "/v1/messages", `{"system":[{"type":"text","text":"SECRET s","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"a SECRET"},{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA"}}]}]}`,
		[]string{"system: SECRET s", "user: a SECRET", "user: "}, true},
	{"google", "google_ai", "/x", `{"systemInstruction":{"parts":[{"text":"s"}]},"contents":[{"role":"user","parts":[{"text":"SECRET"},{"inlineData":{"mimeType":"image/png","data":"AA"}}]},{"role":"model","parts":[{"text":"ok"}]}]}`,
		[]string{"system: s", "user: SECRET", "assistant: ok"}, true},
	// Documents and search results.
	{"anthropic documents", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"document","title":"T","context":"C","source":{"type":"text","media_type":"text/plain","data":"doc SECRET"}},{"type":"search_result","source":"https://s","title":"R","content":[{"type":"text","text":"res SECRET"}]},{"type":"text","text":"read it"}]},{"role":"user","content":"last"}]}`,
		[]string{"user: read it", "user: T", "user: C", "user: doc SECRET", "user: R", "user: res SECRET", "user: last"}, false}, // the search result's source
	{"anthropic base64 text document", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"text/plain","data":"U0VDUkVU"}}]}]}`,
		[]string{"user: "}, false},
	// Bedrock.
	{"converse", "bedrock", "/model/m/converse", `{"system":[{"text":"s SECRET"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a SECRET"},{"image":{"format":"png","source":{"bytes":"AA"}}},{"document":{"format":"txt","name":"d","source":{"text":"doc SECRET"}}}]},{"role":"assistant","content":[{"text":"ok"}]}]}`,
		[]string{"system: s SECRET", "user: a SECRET", "user: d", "user: doc SECRET", "assistant: ok"}, false},
	{"converse prompt variables", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"}]}],"promptVariables":{"v":{"text":"SECRET"}}}`,
		[]string{"user: a", "user: SECRET"}, false},
	{"invoke anthropic", "bedrock", "/model/m/invoke", `{"anthropic_version":"b","system":"s","messages":[{"role":"user","content":[{"type":"text","text":"SECRET"}]}]}`,
		[]string{"system: s", "user: SECRET"}, true},
	{"invoke chat", "bedrock", "/model/m/invoke", `{"messages":[{"role":"user","content":"SECRET"}],"max_tokens":5}`, []string{"user: SECRET"}, true},
	{"invoke titan", "bedrock", "/model/m/invoke", `{"inputText":"SECRET","textGenerationConfig":{"maxTokenCount":5}}`, []string{"user: SECRET"}, true},
	{"invoke llama", "bedrock", "/model/m/invoke", `{"prompt":"SECRET"}`, []string{"user: SECRET"}, true},
	// Hugging Face.
	{"huggingface", "huggingface", "/x", `{"inputs":"SECRET","parameters":{"max_new_tokens":5}}`, []string{"user: SECRET"}, true},
	{"huggingface chat", "huggingface", "/x", `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"SECRET"}]}`, []string{"system: s", "user: SECRET"}, true},
	// Unknown parts.
	{"openai unknown part", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"input_text","text":"a SECRET"},{"type":"new","note":{"body":"b SECRET"}}]}]}`,
		[]string{"user: a SECRET", "user: b SECRET"}, false},
	{"openai file", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"file","file":{"file_data":"AA"}}]}]}`, []string{"user: a"}, false},
	// Google.
	{"google system_instruction", "google_ai", "/x", `{"system_instruction":{"parts":[{"text":"SECRET"}]},"contents":[{"parts":[{"text":"hi"}]}]}`, []string{"system: SECRET", "user: hi"}, true},
	{"google single objects", "vertex", "/x", `{"system_instruction":{"parts":{"text":"SECRET s"}},"contents":{"role":"user","parts":{"text":"SECRET"}}}`, []string{"system: SECRET s", "user: SECRET"}, true},
	{"google openai path", "google_ai", "/v1beta/openai/chat/completions", `{"messages":[{"role":"system","content":"s"},{"role":"user","content":"SECRET"}]}`, []string{"system: s", "user: SECRET"}, true},
	{"google text file", "google_ai", "/x", `{"contents":[{"parts":[{"inlineData":{"mimeType":"text/plain","data":"U0VDUkVU"}}]}]}`, []string{"user: "}, false},
	{"google embedding", "google_ai", "/x", `{"content":{"parts":[{"text":"SECRET"}]}}`, []string{"user: SECRET"}, false},
	{"vertex rawPredict", "vertex", "/x:rawPredict", `{"anthropic_version":"v","system":"SECRET s","messages":[{"role":"user","content":"SECRET"}]}`, []string{"system: SECRET s", "user: SECRET"}, true},
	// Prompts.
	{"ollama generate", "ollama", "/api/generate", `{"model":"m","system":"s","prompt":"SECRET","suffix":"x"}`, []string{"system: s", "user: SECRET", "user: x"}, true},
	{"ollama completions", "ollama", "/v1/completions", `{"model":"m","prompt":"SECRET"}`, []string{"user: SECRET"}, true},
	{"ollama responses", "ollama", "/v1/responses", `{"model":"m","input":"SECRET"}`, []string{"user: SECRET"}, true},
	{"anthropic complete", "anthropic", "/v1/complete", `{"model":"m","prompt":"SECRET"}`, []string{"user: SECRET"}, true},
	// Anthropic's API on another vendor.
	{"system on /v1/messages", "ollama", "/llm/call/x/v1/messages", `{"system":"SECRET","messages":[{"role":"user","content":"hi"}]}`, []string{"system: SECRET", "user: hi"}, true},
	{"system elsewhere", "openai", "/v1/chat/completions", `{"system":"x","messages":[{"role":"user","content":"hi"}]}`, []string{"user: hi", "system: x"}, true},
	// A field for a prompt that the shape of the request does not read.
	{"template beside an input", "ollama", "/api/generate", `{"input":"safe","template":"SECRET"}`, []string{"user: safe", "user: SECRET"}, false},
	{"prompt in another letter case", "ollama", "/api/generate", `{"input":"safe","Prompt":"SECRET"}`, []string{"user: safe", "user: SECRET"}, false},
	{"input in another letter case", "ollama", "/api/embed", `{"input":"safe","Input":["SECRET","b"]}`, []string{"user: safe", "user: SECRET", "user: b"}, false},
	{"messages under an input in another letter case", "ollama", "/v1/responses", `{"input":"safe","Input":[{"Role":"user","Content":"SECRET"}]}`, []string{"user: safe", "user: SECRET"}, false},
	{"parts under an input in another letter case", "ollama", "/v1/responses", `{"input":"safe","Input":[{"role":"user","content":[{"type":"input_text","Text":"SECRET"}]}]}`, []string{"user: safe", "user: SECRET"}, false},
	{"instructions in another letter case", "ollama", "/v1/responses", `{"input":"safe","Instructions":"SECRET"}`, []string{"user: safe", "system: SECRET"}, false},
	{"prompt beside messages", "ollama", "/api/generate", `{"messages":[{"role":"user","content":"safe"}],"prompt":"SECRET"}`, []string{"user: safe", "user: SECRET"}, true},
	{"input beside messages", "ollama", "/v1/responses", `{"messages":[{"role":"user","content":"safe"}],"input":[{"role":"user","content":"SECRET"}]}`, []string{"user: safe", "user: SECRET"}, true},
	{"instruction as one object", "ollama", "/api/chat", `{"messages":[{"role":"user","content":"safe"}],"systemInstruction":{"role":"user","parts":[{"text":"SECRET"}]}}`, []string{"user: safe", "system: SECRET"}, true},
	{"other strings of a prompt field", "openai", "/x", `{"messages":[{"role":"user","content":"hi"}],"system":[{"type":"text","text":"SECRET","note":"x"}],"template":{"id":"x"}}`, []string{"user: hi", "system: SECRET"}, false},
	{"guarded content", "bedrock", "/model/m/converse", `{"system":[{"guardContent":{"text":{"text":"SECRET s","qualifiers":["guard_content"]}}}],"messages":[{"role":"user","content":[{"guardContent":{"text":{"text":"SECRET","qualifiers":["query"]}}},{"guardContent":{"image":{"format":"png","source":{"bytes":"AA"}}}}]}]}`,
		[]string{"system: SECRET s", "user: ", "user: SECRET"}, false},
	{"a guarded image", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"},{"guardContent":{"image":{"format":"png","source":{"bytes":"AA"}}}}]}]}`, []string{"user: a"}, false},
	{"system without a text", "bedrock", "/model/m/converse", `{"system":[{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a"}]}]}`, []string{"user: a"}, true},
	{"system beside typed parts", "bedrock", "/model/m/invoke", `{"system":[{"text":"SECRET"}],"messages":[{"role":"user","content":[{"type":"text","text":"safe"}]}]}`, []string{"user: safe", "system: SECRET"}, true},
	{"an instruction's role", "google_ai", "/x", `{"systemInstruction":{"role":"user","parts":[{"text":"SECRET"}]},"contents":[{"parts":[{"text":"hi"}]}]}`, []string{"system: SECRET", "user: hi"}, true},
	{"outputs without a message", "bedrock", "/openai/v1/responses", `{"previous_response_id":"r","input":[{"type":"function_call_output","call_id":"c","output":"x"}]}`, nil, false},
	// Decisions.
	{"decision", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"model":"m","input":"a SECRET","questions":[{"type":"choice","name":"q","instructions":"SECRET?","choices":[{"value":"v","description":"SECRET d"}]},{"type":"score","name":"r","instructions":"i","levels":[{"label":"low"}]}]}`,
		[]string{"system: SECRET?", "system: i", "user: a SECRET"}, false},
	{"systemone", requestFilterFormatSystemOne, "/v1/systemone", `{"model":"m","state":"a SECRET","questions":{"q/1":{"type":"choice","instructions":"i SECRET","criteria":{"a":"SECRET"}},"r":{"type":"score","instructions":"j","criteria":["low"]}}}`,
		[]string{"system: i SECRET", "system: j", "user: a SECRET"}, false},
	// Embeddings and Responses keep their extractors.
	{"embeddings", requestFilterFormatOpenAIInput, "/v1/embeddings", `{"model":"m","input":["SECRET","b"]}`, []string{"user: SECRET", "user: b"}, true},
	{"responses", requestFilterFormatOpenAIResponses, "/v1/responses", `{"instructions":"s","input":[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":"b"}]}]}`, []string{"system: s", "user: a\nb"}, true},
	{"responses file", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_file","file_data":"AA"}]}]}`, []string{"user: a"}, false},
	// Tool and thinking text is not in the view.
	{"openai tools", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{\"q\":1}"}}]},{"role":"tool","tool_call_id":"c","content":"r SECRET"}]}`,
		[]string{"user: a", "assistant: ", "tool: r SECRET"}, false},
	{"anthropic tools", "anthropic", "/v1/messages", `{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"s"},{"type":"text","text":"SECRET"},{"type":"tool_use","id":"c","name":"f","input":{"q":"x"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"r"}]}]}`,
		[]string{"assistant: SECRET", "user: "}, false},
	{"anthropic tool result alone", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":"r"}]}]}]}`, []string{"user: "}, false},
	{"google tools", "google_ai", "/x", `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"r":"x"}}}]}]}`, []string{"user: "}, false},
	{"converse tools", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"toolResult":{"toolUseId":"c","content":[{"text":"r"}]}}]}]}`, []string{"user: "}, false},
	{"anthropic blocks in openai's format", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"r"},{"type":"thinking","thinking":"hm"},{"type":"text","text":"SECRET"}]}]}`, []string{"user: SECRET"}, false},
	{"huggingface tools", "huggingface", "/x", `{"messages":[{"role":"user","content":"SECRET"},{"role":"tool","tool_call_id":"c","content":"r"}]}`, []string{"user: SECRET", "tool: "}, false},
	{"google openai path, tools", "google_ai", "/x", `{"messages":[{"role":"tool","tool_call_id":"c","content":"r"},{"role":"user","content":"SECRET"}]}`, []string{"tool: ", "user: SECRET"}, false},
	{"bedrock chat, tools", "bedrock", "/model/m/invoke", `{"messages":[{"role":"tool","content":"r"},{"role":"user","content":[{"type":"text","text":"SECRET"}]}]}`, []string{"tool: ", "user: SECRET"}, false},
	{"converse reasoning", "bedrock", "/model/m/converse", `{"messages":[{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"hm"}}},{"text":"SECRET"}]}]}`, []string{"assistant: SECRET"}, false},
	{"ollama responses items", "ollama", "/v1/responses", `{"model":"m","instructions":"s SECRET","input":[{"role":"user","content":[{"type":"input_text","text":"a SECRET"}]},{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"hm"}]},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"r"},{"type":"message","role":"assistant","content":"ok"}]}`,
		[]string{"system: s SECRET", "user: a SECRET", "assistant: ok"}, false},
	{"refusal", "openai", "/v1/chat/completions", `{"messages":[{"role":"assistant","content":null,"refusal":"no"}]}`, []string{"assistant: "}, false},
	{"a user's name", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","name":"x","content":"a"}]}`, []string{"user: a"}, false},
	// Requests with an input: only its texts, no keywords, ids or tool definitions.
	{"bedrock responses", "bedrock", "/openai/v1/responses", `{"instructions":"s SECRET","client_metadata":{"a":"x"},"tools":[{"type":"function","name":"f","description":"x"}],"input":[{"type":"message","id":"i","role":"developer","content":[{"type":"input_text","text":"d"}]},{"role":"user","content":[{"type":"input_text","text":"a SECRET"}]},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"}]}`,
		[]string{"system: s SECRET", "system: d", "user: a SECRET"}, false},
	{"responses text on bedrock", "bedrock", "/openai/v1/responses", `{"input":"SECRET","tools":[{"name":"x"}]}`, []string{"user: SECRET"}, false},
	{"interactions", "google_ai", "/v1beta/interactions", `{"system_instruction":"s SECRET","tools":[{"type":"function","name":"f"}],"input":[{"type":"user_input","content":[{"type":"text","text":"a SECRET"},{"type":"image","data":"AA","mime_type":"image/png"}]},{"type":"thought","signature":"g","summary":[{"type":"text","text":"hm"}]},{"type":"function_call","id":"c","name":"f","arguments":{"a":"x"}},{"type":"function_result","call_id":"c","result":[{"type":"text","text":"r"}]},{"type":"model_output","content":[{"type":"text","text":"ok"}]},{"type":"text","text":"b SECRET"}]}`,
		[]string{"system: s SECRET", "user: a SECRET", "assistant: ok", "user: b SECRET"}, false},
	{"interactions text", "google_ai", "/v1beta/interactions", `{"system_instruction":"s","tools":[{"name":"f"}],"input":"SECRET"}`, []string{"system: s", "user: SECRET"}, false},
	{"text under a tool argument's id", "anthropic", "/v1/messages", `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c","input":{"id":"x"}}]}]}`, []string{"assistant: "}, false},
	{"text beside an image", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","note":"x","source":{"type":"base64","media_type":"image/png","data":"AA"}}]}]}`, []string{"user: "}, false},
	// Text a script does not see, each beside a message it does see.
	{"unknown top-level field", "openai", "/x", `{"notes":"x","messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"unknown number", "openai", "/x", `{"pin":1234,"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"tool definitions", "openai", "/x", `{"tools":[{"type":"function","function":{"name":"f","description":"d"}}],"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"no tools", "openai", "/x", `{"tools":[],"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, true},
	{"schema with descriptions", "openai", "/x", `{"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{"description":"d"}}},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"response format", "openai", "/x", `{"response_format":{"type":"json_object"},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, true},
	{"schema, ollama", "ollama", "/x", `{"format":{"type":"object","properties":{"a":{"description":"d"}}},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"chat_template", "openai", "/x", `{"chat_template":"t","messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"chat_template_kwargs", "openai", "/x", `{"chat_template_kwargs":{"a":"t"},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"prediction", "openai", "/x", `{"prediction":{"type":"content","content":"p"},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"cachedContent", "google_ai", "/x", `{"cachedContent":"c","contents":[{"parts":[{"text":"a"}]}]}`, []string{"user: a"}, false},
	{"a setting that only mentions a schema", "ollama", "/api/generate", `{"model":"schema-llama","metadata":{"schema_version":"SCHEMA 1"},"prompt":"a SECRET"}`, []string{"user: a SECRET"}, true},
	{"google schema", "google_ai", "/x", `{"generationConfig":{"responseSchema":{"description":"d"}},"contents":[{"parts":[{"text":"a"}]}]}`, []string{"user: a"}, false},
	{"context management, Claude Code", "anthropic", "/v1/messages", `{"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, true},
	{"context management, numbers", "anthropic", "/v1/messages", `{"context_management":{"edits":[{"type":"clear_tool_uses_20250919","trigger":{"type":"input_tokens","value":30000},"keep":{"type":"tool_uses","value":3},"clear_at_least":{"type":"input_tokens","value":5000},"clear_tool_inputs":true},{"type":"compact_20260112","trigger":{"type":"input_tokens","value":150000},"pause_after_compaction":false,"instructions":null}]},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, true},
	{"compaction instructions", "anthropic", "/v1/messages", `{"context_management":{"edits":[{"type":"compact_20260112","instructions":"SUMMARISE"}]},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"compaction instructions, ollama", "ollama", "/v1/messages", `{"context_management":{"edits":[{"type":"compact_20260112","instructions":"all"}]},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"context management, unknown text", "anthropic", "/v1/messages", `{"context_management":{"edits":[{"type":"clear_tool_uses_20250919","exclude_tools":["x"]}]},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"context management, unknown type", "anthropic", "/v1/messages", `{"context_management":{"edits":[{"type":"note to the model"}]},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"context management, unknown key", "anthropic", "/v1/messages", `{"context_management":{"note":1},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"context management, posing as an image", "anthropic", "/v1/messages", `{"context_management":{"type":"image","source":"x"},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"grammar", "openai", "/x", `{"response_format":{"type":"grammar","grammar":"g"},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"huggingface parameters as text", "huggingface", "/x", `{"inputs":"SECRET","parameters":"p"}`, []string{"user: SECRET"}, false},
	{"huggingface parameters as a list", "huggingface", "/x", `{"inputs":"SECRET","parameters":["p"]}`, []string{"user: SECRET"}, false},
	{"ollama generate beside an input", "ollama", "/api/generate", `{"model":"m","input":"x","system":"s SECRET","prompt":"a SECRET","suffix":"b"}`, []string{"user: x", "system: s SECRET", "user: a SECRET", "user: b"}, true},
	// Text in the names of members, and what stands under them.
	{"keys of an unnamed tool", "openai", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"function":{"name":"","parameters":{"properties":{"SCHEMA text":{"description":""}}}}}]}`, []string{"user: hi"}, false},
	{"keys of an empty table", "huggingface", "/x", `{"inputs":{"query":"q","table":{"KEY":[""]}},"input":""}`, []string{"user: q"}, false},
	{"keys of a call", "google_ai", "/x", `{"contents":[{"role":"user","parts":[{"text":"a"}]},{"role":"model","parts":[{"functionCall":{"args":{"KEY":""}}}]}]}`, []string{"user: a", "assistant: "}, false},
	{"known key under an unknown one", "openai", "/x", `{"KEY":{"content":null},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"unknown key, null", "openai", "/x", `{"KEY":null,"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"field without a name", "openai", "/x", `{"":"x","messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"field named like two settings", "openai", "/x", `{"stop user":"x","messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"prompt field without a name", "ollama", "/api/generate", `{"":"SECRET","model stream":"b","prompt":"a"}`, []string{"user: SECRET", "user: b", "user: a"}, false},
	{"unknown role", "openai", "/x", `{"messages":[{"role":"KEY","content":"a"}]}`, []string{"user: a"}, false},
	{"text under an image", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/i","note":"x"}}]}]}`, []string{"user: "}, false},
	// What clients send with a plain chat.
	{"openai client", "openai", "/x", `{"tools":[],"tool_choice":"auto","messages":[{"role":"developer","content":"d"},{"role":"assistant","content":"SECRET","refusal":null,"audio":null,"function_call":null,"tool_calls":null,"annotations":[]},{"role":"user","content":[{"type":"text","text":"b"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA","detail":"auto"}}]}]}`, []string{"user: d", "assistant: SECRET", "user: b"}, true},
	{"google settings", "google_ai", "/x", `{"generationConfig":{"temperature":1},"contents":[{"parts":[{"text":"a"}]}]}`, []string{"user: a"}, true},
	{"previous_response_id", requestFilterFormatOpenAIResponses, "/v1/responses", `{"previous_response_id":"r","input":"a"}`, []string{"user: a"}, false},
	{"conversation", requestFilterFormatOpenAIResponses, "/v1/responses", `{"conversation":"c","input":"a"}`, []string{"user: a"}, false},
	{"stored prompt", requestFilterFormatOpenAIResponses, "/v1/responses", `{"prompt":{"id":"p","variables":{"v":"b"}},"input":"a"}`, []string{"user: b", "user: a"}, false},
	{"responses calls", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"user","content":"a"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"}]}`, []string{"user: a", "assistant: {}"}, false},
	{"responses reasoning", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"user","content":"a"},{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"b"}],"encrypted_content":"e"}]}`, []string{"user: a", "assistant: b"}, false},
	{"responses item with a content nobody reads", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"user","content":"a"},{"type":"item_reference","id":"i","content":"b"}]}`, []string{"user: a"}, false},
	{"responses refusal with a text", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"assistant","content":[{"type":"refusal","refusal":"a","text":"b"}]}]}`, []string{"assistant: a"}, false},
	{"responses history", requestFilterFormatOpenAIResponses, "/v1/responses", `{"model":"m","instructions":null,"stop":["x"],"metadata":{"a":"b"},"input":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","phase":"final_answer","content":[{"type":"output_text","text":"a","annotations":[],"logprobs":[]}]},{"role":"user","content":[{"type":"input_text","text":"b"},{"type":"input_image","image_url":null,"file_id":"file_1","detail":"high"}]}]}`, []string{"assistant: a", "user: b"}, true},
	{"responses image", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"data:image/png;base64,AA"}]}]}`, []string{"user: a"}, true},
	{"moderation parts", requestFilterFormatOpenAIInput, "/v1/moderations", `{"input":[{"type":"image_url","image_url":{"url":"https://x/i"},"text":"b"},{"type":"text","text":"a"}]}`, []string{"user: a"}, false},
	{"ollama generate context", "ollama", "/api/generate", `{"model":"m","prompt":"a","context":[1,2]}`, []string{"user: a"}, false},
	{"ollama generate images", "ollama", "/api/generate", `{"model":"m","prompt":"a","images":["AA"]}`, []string{"user: a", "user: AA"}, true},
	{"google video", "google_ai", "/x", `{"contents":[{"parts":[{"text":"a"},{"fileData":{"mimeType":"video/mp4","fileUri":"gs://b/v"}}]}]}`, []string{"user: a"}, true},
	{"openai audio", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"input_audio","input_audio":{"data":"AA","format":"wav"}}]}]}`, []string{"user: a"}, true},
	{"ollama prompt beside messages", "ollama", "/x", `{"prompt":"b","messages":[{"role":"user","content":"a"}]}`, []string{"user: a", "user: b"}, true},
	{"token array", "ollama", "/v1/completions", `{"model":"m","prompt":[1,2]}`, nil, false},
	{"huggingface table", "huggingface", "/x", `{"inputs":{"query":"SECRET","table":{"Stars":["1"]}}}`, []string{"user: SECRET", "user: 1"}, false},
	{"huggingface labels", "huggingface", "/x", `{"inputs":"SECRET","parameters":{"candidate_labels":["b"]}}`, []string{"user: SECRET"}, false},
	// Settings are never messages, whatever they hold: a schema in one, or a
	// text, only makes the view incomplete.
	{"schema in a prompt's settings", "ollama", "/v1/completions", `{"model":"m SCHEMA","user":"u","metadata":{"input_schema":{"description":"d"}},"prompt":"SECRET"}`, []string{"user: SECRET"}, false},
	{"schema text in a prompt's settings", "ollama", "/v1/completions", `{"model":"m","metadata":{"schema":"d"},"prompt":"SECRET"}`, []string{"user: SECRET"}, false},
	{"ollama generate schema", "ollama", "/api/generate", `{"model":"m","format":{"type":"object","properties":{"a":{"description":"d"}}},"prompt":"SECRET"}`, []string{"user: SECRET"}, false},
	{"google schema beside no messages", "google_ai", "/x", `{"generationConfig":{"responseSchema":{"description":"d"}},"content":{"parts":[{"text":"SECRET"}]}}`, []string{"user: SECRET"}, false},
	{"huggingface settings", "huggingface", "/x", `{"inputs":"SECRET","parameters":{"aggregation_strategy":"simple"}}`, []string{"user: SECRET"}, false},
	{"decision question names", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"input":"SECRET","questions":[{"name":"n","instructions":"i"}]}`, []string{"system: i", "user: SECRET"}, false},
	{"key of an unknown part", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"text","text":"a","facts":{"b":1}}]}]}`, []string{"user: a"}, false},
	{"converse model fields", "bedrock", "/x", `{"additionalModelRequestFields":{"a":"b"},"messages":[{"role":"user","content":[{"text":"a"}]}]}`, []string{"user: a"}, false},
	// An address that holds a document, or may.
	{"document as an image", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:application/pdf;base64,JVBERi0="}}]}]}`, []string{"user: "}, false},
	{"document as an image address", "google_ai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":"data:application/pdf;base64,JVBERi0="}]}]}`, []string{"user: "}, false},
	{"document as an image, upper case", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"DATA:Application/PDF;base64,JVBERi0="}}]}]}`, []string{"user: "}, false},
	{"document as an image address, upper case", "google_ai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":"DATA:Application/PDF;base64,JVBERi0="}]}]}`, []string{"user: "}, false},
	{"document as an image, text", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:,hello"}}]}]}`, []string{"user: "}, false},
	{"document as an image address, text", "google_ai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":"data:,hello"}]}]}`, []string{"user: "}, false},
	{"document as an image, blank first", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":" data:application/pdf;base64,JVBERi0="}}]}]}`, []string{"user: "}, false},
	{"document as an image address, blank first", "google_ai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":" data:application/pdf;base64,JVBERi0="}]}]}`, []string{"user: "}, false},
	{"document as an image, unknown scheme", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x:y"}}]}]}`, []string{"user: "}, false},
	{"document as an image address, unknown scheme", "google_ai", "/x", `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":"x:y"}]}]}`, []string{"user: "}, false},
	{"document as an input_image", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"data:application/pdf;base64,JVBERi0="}]}]}`, []string{"user: a"}, false},
	{"document as an image source", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"data:application/pdf;base64,JVBERi0="}}]}]}`, []string{"user: "}, false},
	{"document as a file address", "google_ai", "/x", `{"contents":[{"parts":[{"text":"a"},{"fileData":{"mimeType":"image/png","fileUri":"data:application/pdf;base64,JVBERi0="}}]}]}`, []string{"user: a"}, false},
	{"document as image data", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"data:application/pdf;base64,JVBERi0="}}]}]}`, []string{"user: "}, false},
	{"data of no type", "google_ai", "/x", `{"contents":[{"parts":[{"text":"a"},{"inlineData":{"data":"AA"}}]}]}`, []string{"user: a"}, false},
	{"file of no type", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"file_id":"f"}]}]}`, []string{"user: a"}, false},
	{"image in a text part", "openai", "/x", `{"messages":[{"role":"user","content":[{"type":"text","text":"a","image_url":{"url":"https://x/i"}}]}]}`, []string{"user: a"}, false},
	{"image address", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"HTTPS://x/i.png"}},{"type":"text","text":"a"}]}]}`, []string{"user: a"}, true},
	// Settings that hold objects.
	{"responses settings", requestFilterFormatOpenAIResponses, "/v1/responses", `{"text":{"verbosity":"low","format":{"type":"text"}},"reasoning":{"effort":"low","summary":"auto"},"tool_choice":{"type":"function","name":"f"},"input":"a"}`, []string{"user: a"}, true},
	{"responses schema", requestFilterFormatOpenAIResponses, "/v1/responses", `{"text":{"format":{"type":"json_schema","name":"n","description":"d","schema":{"type":"object"}}},"input":"a"}`, []string{"user: a"}, false},
	{"anthropic settings", "anthropic", "/v1/messages", `{"output_config":{"effort":"low"},"thinking":{"type":"enabled","budget_tokens":1024},"tool_choice":{"type":"tool","name":"f"},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, true},
	{"anthropic schema", "anthropic", "/v1/messages", `{"output_config":{"format":{"type":"json_schema","schema":{"description":"d"}}},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, false},
	{"openai settings", "openai", "/x", `{"audio":{"voice":"v","format":"wav"},"modalities":["text"],"stream_options":{"include_usage":true},"tool_choice":{"type":"function","function":{"name":"f"}},"messages":[{"role":"user","content":"a"}]}`, []string{"user: a"}, true},
	{"google speech", "google_ai", "/x", `{"generationConfig":{"speechConfig":{"voiceConfig":{"prebuiltVoiceConfig":{"voiceName":"v"}}}},"safetySettings":[{"category":"c","threshold":"t"}],"contents":[{"parts":[{"text":"a"}]}]}`, []string{"user: a"}, true},
	{"converse settings", "bedrock", "/model/m/converse", `{"guardrailConfig":{"guardrailIdentifier":"g","guardrailVersion":"1","trace":"enabled"},"requestMetadata":{"k":"v"},"inferenceConfig":{"stopSequences":["x"]},"messages":[{"role":"user","content":[{"text":"a"}]}]}`, []string{"user: a"}, true},
	{"converse schema", "bedrock", "/model/m/converse", `{"outputConfig":{"textFormat":{"type":"json_schema","structure":{"jsonSchema":{"schema":"{}","name":"n","description":"d"}}}},"messages":[{"role":"user","content":[{"text":"a"}]}]}`, []string{"user: a"}, false},
	// Shapes the gateway has no list of.
	{"vertex predict", "vertex", "/x:predict", `{"instances":[{"prompt":"SECRET"}],"parameters":{"sampleCount":1}}`, []string{"user: SECRET"}, false},
	{"google countTokens", "google_ai", "/v1beta/models/m:countTokens", `{"generateContentRequest":{"model":"m","contents":[{"parts":[{"text":"SECRET"}]}]}}`, []string{"user: m", "user: SECRET"}, false},
	{"google batch embeddings", "google_ai", "/v1beta/models/m:batchEmbedContents", `{"requests":[{"content":{"parts":[{"text":"SECRET"}]}}]}`, []string{"user: SECRET"}, false},
	{"bedrock cohere chat", "bedrock", "/model/m/invoke", `{"message":"SECRET","chat_history":[{"role":"USER","message":"b"}]}`, []string{"user: SECRET", "user: USER", "user: b"}, false},
	{"bedrock cohere embeddings", "bedrock", "/model/m/invoke", `{"texts":["SECRET"],"input_type":"search_query"}`, []string{"user: SECRET", "user: search_query"}, false},
	// Bodies that can't be read.
	{"not JSON", "google_ai", "/x", `{"contents":[]} x`, nil, false},
	{"empty", "openai", "/x", ``, nil, false},
	{"decision of a wrong type", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"input":7,"questions":[{"instructions":"x"}]}`, nil, false},
}

func TestScriptMessages_EveryShape(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range scriptViews {
		t.Run(tc.name, func(t *testing.T) {
			v, texts, out := viewOf(t, p, tc.format, tc.path, tc.body)
			assert.Equal(t, tc.want, texts)
			assert.Equal(t, tc.complete, v.complete, "complete")
			if len(out) == 0 {
				return
			}
			same, err := v.apply(out, []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(same), "unchanged messages keep the body")
			if !v.inPlace {
				return // their reconstructors write changes
			}

			for i := range out {
				out[i]["content"] = strings.ReplaceAll(out[i]["content"].(string), "SECRET", "[X]")
			}
			got, err := v.apply(out, []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(tc.body, "SECRET", "[X]"), string(got))
		})
	}
}

// notShown are the places whose text no script is shown and that leave the
// view complete, with the reason.
var notShown = []struct {
	path   *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`^/(model|user|metadata|requestMetadata|anthropic_version)(/|$)`), "names and metadata: no part of the prompt"},
	{regexp.MustCompile(`^/(stop(/\d+)?|inferenceConfig/stopSequences/\d+)$`), "where the answer ends, not shown to the model"},
	{regexp.MustCompile(`^/(tool_choice|response_format/type|format|modalities/\d+|text/verbosity|text/format/type|reasoning/(effort|summary)|output_config/effort|output_config/format/type|thinking/type|audio/format|safetySettings/\d+/(category|threshold)|outputConfig/textFormat/type|guardrailConfig/trace)$`),
		"a keyword; the vendor refuses any other"},
	{regexp.MustCompile(`^/tool_choice/(type|name|function/name)$|^/audio/voice$|/voiceName$|^/guardrailConfig/guardrail(Identifier|Version)$`), "the name or id of a tool, a voice or a guardrail"},
	{regexp.MustCompile(`^/(generationConfig|textGenerationConfig|inferenceConfig|guardrailConfig|outputConfig|options|stream_options|text|reasoning|thinking|output_config|audio|tool_choice|safetySettings)/(.+/)?MARK( text)?$`),
		"a setting the gateway doesn't know, inside one it knows; the vendor defines them, and raw_input has it"},
	{regexp.MustCompile(`^/(parameters|response_format)/MARK$`), "a number, a switch or null: a text there makes the view incomplete"},
	{regexp.MustCompile(`^/input/\d+/id$`), "an id"},
	{regexp.MustCompile(`/(data|bytes|file_id)$`), "an image, audio or video"},
}

// Whatever is put into a request, scripts are shown it or are told that they
// don't see all of it: a member with a marked name in every object, a mark in
// place of every string, and that again with each member missing.
func TestScriptMessages_CompleteHidesNothing(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	const mark = "MARK"
	whole := map[string]bool{}
	for _, tc := range scriptViews {
		if tc.complete {
			whole[tc.format] = true
		}
		var body any
		if json.Unmarshal([]byte(tc.body), &body) != nil {
			continue
		}
		check := func(path string) {
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			r := httptest.NewRequest(http.MethodPost, tc.path, nil)
			base, _ := p.messageExtractorRegistry.Extract(tc.format, r, raw)
			v := p.readScriptMessages(r, tc.format, raw, base)
			if !v.complete || slices.ContainsFunc(v.messages, func(m scriptMessage) bool { return strings.Contains(m.text, mark) }) {
				return
			}
			for _, place := range notShown {
				if place.path.MatchString(path) {
					return
				}
			}
			t.Errorf("%s: complete, but %s is not shown: %s", tc.name, path, raw)
		}
		var put func(path string, v any, set func(any), without bool)
		put = func(path string, v any, set func(any), without bool) {
			switch v := v.(type) {
			case string:
				set(mark)
				check(path)
				set(v)
			case []any:
				for i, e := range v {
					put(path+"/"+strconv.Itoa(i), e, func(e any) { v[i] = e }, without)
				}
			case map[string]any:
				for _, e := range []any{mark, "", nil, 0, false, map[string]any{}, []any{}, map[string]any{"content": nil}} {
					v[mark] = e
					if place := path + "/" + mark; e == mark {
						check(place + " text")
					} else {
						check(place)
					}
				}
				delete(v, mark)
				for _, k := range slices.Sorted(maps.Keys(v)) {
					e := v[k]
					put(path+"/"+k, e, func(e any) { v[k] = e }, without)
					if without {
						delete(v, k)
						put("", body, nil, false)
						v[k] = e
					}
				}
			}
		}
		put("", body, nil, true)
	}
	for _, format := range []string{"openai", "anthropic", "google_ai", "vertex", "bedrock", "huggingface", "ollama", requestFilterFormatOpenAIInput, requestFilterFormatOpenAIResponses} {
		assert.True(t, whole[format], "no complete request of %s", format)
	}
}

// On requests the extractors read whole, scripts get the same messages.
func TestScriptMessages_SameAsTheExtractorOnPlainRequests(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range []struct{ format, body string }{
		{"openai", `{"messages":[{"role":"developer","content":"d"},{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"role":"assistant","content":""},{"role":"tool","tool_call_id":"c","content":"r"},{"role":"function","name":"f","content":"r"},{"content":null},{"role":"user","content":[]}]}`},
		{"openai", `{"messages":[]}`},
		{"openai", `{"messages":null}`},
		{"ollama", `{"messages":[{"role":"system","content":"s"},{"role":"user","content":"a","images":["AA"]}]}`},
		{"anthropic", `{"system":"","messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"role":"assistant","content":"x"},{"role":"system","content":"y"}]}`},
		{"google_ai", `{"systemInstruction":{"parts":[{"text":"s"},{"text":"t"}]},"contents":[{"parts":[{"text":"a"},{"text":"b"}]},{"role":"model","parts":[]},{"role":"user"}]}`},
		{"vertex", `{"contents":[{"role":"user","parts":{"text":"a"}},{"parts":[{"text":"b"}]}]}`},
		{"vertex", `{"contents":{"parts":[{"text":"a"}]}}`},
	} {
		base, err := p.messageExtractorRegistry.Extract(tc.format, nil, []byte(tc.body))
		require.NoError(t, err)
		v := p.readScriptMessages(nil, tc.format, []byte(tc.body), base)
		assert.Equal(t, extractedText(base), extractedText(v.contents()), tc.body)
	}
}

func TestScriptMessages_Apply(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	const parts = `{"messages":[{"role":"user","content":[{"type":"text","text":"one"},{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"two","x":1}]}]}`
	for _, tc := range []struct{ name, text, want string }{
		{"first part", "1one!two", `{"messages":[{"role":"user","content":[{"type":"text","text":"1one!"},{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"two","x":1}]}]}`},
		{"last part", "one2", `{"messages":[{"role":"user","content":[{"type":"text","text":"one"},{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"2","x":1}]}]}`},
		{"across parts", "[X]", `{"messages":[{"role":"user","content":[{"type":"text","text":"[X]"},{"type":"image_url","image_url":{"url":"u"}}]}]}`},
	} {
		v, _, out := viewOf(t, p, "openai", "/x", parts)
		out[0]["content"] = tc.text
		got, err := v.apply(out, []byte(parts))
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, string(got), tc.name)
	}

	// Changes inside several parts keep each part, with what it holds besides.
	for _, tc := range [][2]string{
		{"mail SECRET today", "call SECRET now"},
		{"the secret is SECRET", "call SECRET now"},
		{"mail SECRET today", "SECRET is it"},
	} {
		body := `{"messages":[{"role":"user","content":[{"type":"text","text":"` + tc[0] + `"},{"type":"text","text":"` + tc[1] + `","cache_control":{"type":"ephemeral"}}]}]}`
		v, _, out := viewOf(t, p, "anthropic", "/x", body)
		out[0]["content"] = strings.ReplaceAll(out[0]["content"].(string), "SECRET", "[X]")
		got, err := v.apply(out, []byte(body))
		require.NoError(t, err)
		assert.Equal(t, strings.ReplaceAll(body, "SECRET", "[X]"), string(got))
	}

	const chat = `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":null,"tool_calls":[]}]}`
	v, _, _ := viewOf(t, p, "openai", "/x", chat)
	msg := func(role string, content any) map[string]interface{} {
		return map[string]interface{}{"role": role, "content": content}
	}
	for name, out := range map[string][]map[string]interface{}{
		"fewer":              {msg("user", "a")},
		"another role":       {msg("system", "a"), msg("assistant", "")},
		"content not text":   {msg("user", 7), msg("assistant", "")},
		"nothing to replace": {msg("user", "a"), msg("assistant", "new")},
	} {
		_, err := v.apply(out, []byte(chat))
		assert.ErrorIs(t, err, errNotInPlace, name)
	}
}

// Messages a script added or removed: the body is rebuilt in its own shape, or
// kept when it has no messages.
func TestScriptMessages_Rebuild(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range []struct{ name, format, path, body, want string }{
		{"openai", "openai", "/x", `{"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, `{"messages":[{"role":"user","content":"a"}]}`},
		{"google openai path", "google_ai", "/x", `{"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, `{"messages":[{"role":"user","content":"a"}]}`},
		{"vertex rawPredict", "vertex", "/x", `{"anthropic_version":"v","system":"s","messages":[{"role":"user","content":"b"}]}`, `{"anthropic_version":"v","system":"s","messages":[]}`},
		{"ollama /v1/messages", "ollama", "/v1/messages", `{"system":"s","messages":[{"role":"user","content":"b"}]}`, `{"system":"s","messages":[]}`},
		{"google system_instruction", "google_ai", "/x", `{"system_instruction":{"parts":[{"text":"s"}]},"contents":[{"role":"user","parts":[{"text":"b"}]}]}`, `{"systemInstruction":{"parts":[{"text":"s"}]},"contents":[]}`},
		{"ollama generate", "ollama", "/x", `{"system":"s","prompt":"a"}`, `{"system":"s","prompt":"a"}`},
		{"ollama responses", "ollama", "/x", `{"input":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, `{"input":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`},
		{"anthropic complete", "anthropic", "/x", `{"prompt":"a","suffix":"b"}`, `{"prompt":"a","suffix":"b"}`},
	} {
		v, _, out := viewOf(t, p, tc.format, tc.path, tc.body)
		require.Greater(t, len(out), 1, tc.name)
		out = out[:len(out)-1]
		_, err := v.apply(out, []byte(tc.body))
		require.ErrorIs(t, err, errNotInPlace, tc.name)
		got, err := v.rebuild(p.messageReconstructorRegistry, out, []byte(tc.body))
		require.NoError(t, err, tc.name)
		assert.JSONEq(t, tc.want, string(got), tc.name)
	}
	v, _, out := viewOf(t, p, "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"}]},{"role":"user","content":[{"text":"b"}]}]}`)
	_, err := v.rebuild(p.messageReconstructorRegistry, out[:1], nil)
	assert.ErrorContains(t, err, "no message reconstructor", "as before")
}

// Whatever a client sends, reading it and writing it back unchanged neither
// panics nor changes a byte.
func FuzzScriptMessages(f *testing.F) {
	for _, tc := range scriptViews {
		f.Add(tc.format, tc.path, []byte(tc.body))
	}
	p := New(nil, nil, &Config{})
	f.Fuzz(func(t *testing.T, format, path string, body []byte) {
		r := &http.Request{URL: &url.URL{Path: path}}
		v := p.readScriptMessages(r, format, body, nil)
		same := make([]map[string]interface{}, 0, len(v.messages))
		other := make([]map[string]interface{}, 0, len(v.messages))
		for _, m := range v.messages {
			same = append(same, map[string]interface{}{"role": scriptRoleName(m.role), "content": m.text})
			other = append(other, map[string]interface{}{"role": scriptRoleName(m.role), "content": "x"})
		}
		out, err := v.apply(same, body)
		if err != nil || !bytes.Equal(out, body) {
			t.Errorf("unchanged messages: %q, %v", out, err)
		}
		_, _ = v.apply(other, body)
	})
}

// One message of many text parts, read and changed.
func BenchmarkScriptMessages_ManyParts(b *testing.B) {
	p := New(nil, nil, &Config{})
	for _, parts := range []int{40_000, 160_000} {
		b.Run(strconv.Itoa(parts), func(b *testing.B) {
			list := strings.Repeat(`{"type":"text","text":"ab"},`, parts)
			body := []byte(`{"messages":[{"role":"user","content":[` + list[:len(list)-1] + `]}]}`)
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				v := p.readScriptMessages(nil, "openai", body, nil)
				out := []map[string]interface{}{{"role": "user", "content": v.messages[0].text + "c"}}
				if _, err := v.apply(out, body); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkScriptMessages(b *testing.B) {
	p := New(nil, nil, &Config{})
	content, _ := json.Marshal(strings.Repeat("some \"text\" ", 100))
	body := []byte(`{"messages":[` + strings.Repeat(`{"role":"user","content":`+string(content)+`},`, 800) + `{"role":"user","content":"x"}]}`)
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		p.readScriptMessages(nil, "openai", body, nil)
	}
}

// Each message's parts are merged into one, the most costly of the edits.
func BenchmarkScriptMessages_MergeParts(b *testing.B) {
	p := New(nil, nil, &Config{})
	part, _ := json.Marshal(map[string]string{"type": "text", "text": strings.Repeat("some \"text\" ", 25)})
	content := strings.TrimSuffix(strings.Repeat(string(part)+",", 4), ",")
	body := []byte(`{"messages":[` + strings.Repeat(`{"role":"user","content":[`+content+`]},`, 750) + `{"role":"user","content":"x"}]}`)
	v := p.readScriptMessages(nil, "openai", body, nil)
	out := make([]map[string]interface{}, len(v.messages))
	for i, m := range v.messages {
		out[i] = map[string]interface{}{"role": scriptRoleName(m.role), "content": "[X]"}
	}
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		if _, err := v.apply(out, body); err != nil {
			b.Fatal(err)
		}
	}
}

// A message too large to search keeps none of the others from being searched.
func TestScriptMessages_SplitAfterALargeMessage(t *testing.T) {
	p := New(nil, nil, &Config{})
	const parts = 5000
	small := `{"role":"user","content":[{"type":"text","text":"first SECRET part"},{"type":"text","text":"second SECRET part","cache_control":{"type":"ephemeral"}}]}`
	body := []byte(`{"messages":[{"role":"user","content":[` + list(parts, `{"type":"text","text":"some SECRET text"}`) + `]},` + small + `]}`)
	view := p.readScriptMessages(httptest.NewRequest("POST", "/v1/messages", nil), "anthropic", body, nil)
	require.Len(t, view.messages, 2)
	require.Greater(t, parts*len(view.messages[0].text), maxSearch)
	out := make([]map[string]interface{}, 2)
	for i, m := range view.messages {
		out[i] = map[string]interface{}{"role": scriptRoleName(m.role), "content": strings.ReplaceAll(m.text, "SECRET", "[X]")}
	}
	got, err := view.apply(out, body)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "SECRET")
	assert.True(t, strings.HasSuffix(string(got), strings.ReplaceAll(small, "SECRET", "[X]")+`]}`), "%s", got[len(got)-300:])
}

// The limit counts each value that has a path, whatever its kind, in any body
// a script may be given.
func TestScriptMessages_MaxPathBytes(t *testing.T) {
	p := New(nil, nil, &Config{})
	r := httptest.NewRequest("POST", "/x", nil)
	for _, item := range []string{`"ab"`, "1", "null", "true", "{}", "[]"} {
		value := `{"` + strings.Repeat("x", 100_000) + `":[` + list(1000, item) + `]}`
		for _, body := range []string{
			`{"messages":[{"role":"user","content":"a"}],"x":` + value + `}`,
			`[` + value + `]`,
		} {
			assert.NotEmpty(t, p.readScriptMessages(r, "openai", []byte(body), nil).unreadable, "%s in %.10s", item, body)
		}
	}
}

// A rewritten request that can't be read back is not sent: nothing says
// whether it still holds a text the script changed.
func TestWriteScriptMessages_ResultOverMaxPathBytes(t *testing.T) {
	p := New(nil, nil, &Config{})
	r := httptest.NewRequest("POST", "/v1/responses", nil)
	const input = `{"input":[{"role":"user","content":"a secret"}]`
	base, err := p.messageExtractorRegistry.Extract(requestFilterFormatOpenAIResponses, r, []byte(input+`}`))
	require.NoError(t, err)
	view := p.readScriptMessages(r, requestFilterFormatOpenAIResponses, []byte(input+`}`), base)
	changed := []map[string]interface{}{{"role": "user", "content": "a word"}}

	_, err = p.writeScriptMessages(r, requestFilterFormatOpenAIResponses, view, changed, []byte(input+`}`))
	require.NoError(t, err)
	_, err = p.writeScriptMessages(r, requestFilterFormatOpenAIResponses, view, changed,
		[]byte(input+`,"x":{"`+strings.Repeat("x", 100_000)+`":[`+list(1000, "1")+`]}}`))
	require.ErrorContains(t, err, "could not be read back")
}
