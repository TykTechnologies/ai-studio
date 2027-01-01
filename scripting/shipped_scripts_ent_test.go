//go:build enterprise

package scripting

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// shippedScripts returns every script users are offered to copy, by name: the
// templates of the admin UI and the files in examples/filter-scripts. They are
// read from the source, so that a new one is tested too. The name of an example
// for responses starts with "response-".
func shippedScripts(t *testing.T) (request, response map[string]string) {
	t.Helper()
	request, response = map[string]string{}, map[string]string{}

	src, err := os.ReadFile(templateSource)
	if err != nil {
		t.Fatal(err)
	}
	all := string(src)
	requests, responses := strings.Index(all, "\n  request: ["), strings.Index(all, "\n  response: [")
	ids := regexp.MustCompile(`\bid: "([^"]+)"`).FindAllStringSubmatchIndex(all, -1)
	scripts := strings.Count(all, "script: `") // what loadTemplate reads
	if requests < 0 || responses < requests || len(ids) == 0 || len(ids) != scripts {
		t.Fatalf("can't tell the templates apart: %d ids, %d scripts", len(ids), scripts)
	}
	for _, at := range ids {
		id, to := all[at[2]:at[3]], request
		if at[0] > responses {
			to = response
		}
		to["template "+id] = loadTemplate(t, id)
	}

	files, err := filepath.Glob("../examples/filter-scripts/*.tengo")
	if err != nil || len(files) == 0 {
		t.Fatalf("no example scripts: %v", err)
	}
	for _, file := range files {
		script, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name, to := filepath.Base(file), request
		if strings.HasPrefix(name, "response-") {
			to = response
		}
		to["example "+name] = string(script)
	}
	return request, response
}

// chatInput is a script's input for an OpenAI chat request.
func chatInput(t *testing.T, messages ...llms.MessageContent) *ScriptInput {
	t.Helper()
	list := []map[string]string{}
	for _, m := range messages {
		list = append(list, map[string]string{"role": roleName(m.Role), "content": messageText(m)})
	}
	body, err := json.Marshal(map[string]any{"model": "gpt-4o", "messages": list})
	if err != nil {
		t.Fatal(err)
	}
	return &ScriptInput{RawInput: string(body), Messages: messages, Format: "openai", VendorName: "openai", ModelName: "gpt-4o"}
}

// checkerService gives scripts an LLM at url, for tyk.llm.
type checkerService struct {
	ServiceInterface
	url string
}

func (s checkerService) GetLLMByID(uint) (*models.LLM, error) {
	return &models.LLM{Vendor: models.OPENAI, APIKey: "k", APIEndpoint: s.url, Active: true}, nil
}

// A shipped script lets a request or response through that holds nothing it
// looks for, and runs to its end without an error.
func TestShippedScripts_CleanTrafficPasses(t *testing.T) {
	// The model that response scripts ask finds nothing either.
	checker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"no"}}]}`))
	}))
	t.Cleanup(checker.Close)
	svc := checkerService{url: checker.URL}

	system := llms.TextParts(llms.ChatMessageTypeSystem, "You are helpful.")
	question := llms.TextParts(llms.ChatMessageTypeHuman, "Where is the library?")
	answer := llms.TextParts(llms.ChatMessageTypeAI, "Next to the station.")
	result := llms.TextParts(llms.ChatMessageTypeTool, "Library: 1 Station Road")
	long := strings.Repeat("The library is next to the station. ", 20)

	requests := map[string]*ScriptInput{
		"one message":  chatInput(t, question),
		"conversation": chatInput(t, system, question, answer, question),
		"tool result":  chatInput(t, question, result),
		"no message":   chatInput(t),
	}
	responses := map[string]*ScriptInput{
		"whole":        {RawInput: long, IsResponse: true, VendorName: "openai", ModelName: "gpt-4o", StatusCode: 200},
		"first chunk":  {RawInput: "The", CurrentBuffer: "The", IsResponse: true, IsChunk: true, VendorName: "openai", ModelName: "gpt-4o"},
		"later chunk":  {RawInput: "station.", CurrentBuffer: long, IsResponse: true, IsChunk: true, VendorName: "openai", ModelName: "gpt-4o"},
		"empty answer": {IsResponse: true, VendorName: "openai", ModelName: "gpt-4o", StatusCode: 200},
	}

	run := func(scripts map[string]string, inputs map[string]*ScriptInput) {
		for name, script := range scripts {
			for kind, input := range inputs {
				t.Run(name+"/"+kind, func(t *testing.T) {
					in := *input
					out, err := NewFilterRunner(&models.Filter{Name: name, Script: []byte(script)}).RunScript(&in, svc)
					if err != nil {
						t.Fatalf("the script failed, which refuses the request: %v", err)
					}
					if out.Block {
						t.Errorf("blocked: %s", out.Message)
					}
				})
			}
		}
	}
	onRequest, onResponse := shippedScripts(t)
	run(onRequest, requests)
	run(onResponse, responses)
}

// The credentials template blocks a request with a credential, in any user
// message, and names each detector that found one.
func TestBlockCredentialsTemplate_BlocksCredentials(t *testing.T) {
	script := loadTemplate(t, "library-block-secrets")
	clean := llms.TextParts(llms.ChatMessageTypeHuman, "Where is the library?")
	aws := llms.TextParts(llms.ChatMessageTypeHuman, "my key is AKIAIOSFODNN7EXAMPLE")
	two := llms.TextParts(llms.ChatMessageTypeHuman, "keys AKIAIOSFODNN7EXAMPLE and AKIAI44QH7DHBEXAMPLE")
	for name, tc := range map[string]struct {
		messages  []llms.MessageContent
		detectors int
	}{
		"only message":       {[]llms.MessageContent{aws}, 1},
		"before a clean one": {[]llms.MessageContent{aws, clean}, 1},
		"after a clean one":  {[]llms.MessageContent{clean, aws}, 1},
		"two in one message": {[]llms.MessageContent{clean, two}, 2},
		"in two messages":    {[]llms.MessageContent{aws, clean, aws}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			out := runScriptFilter(t, script, chatInput(t, tc.messages...))
			if !out.Block || out.Message != "Request blocked: credentials detected" {
				t.Errorf("block = %v, message = %q", out.Block, out.Message)
			}
			if len(out.ComplianceEvents) != 1 {
				t.Fatalf("compliance events: %+v", out.ComplianceEvents)
			}
			detectors, _ := out.ComplianceEvents[0].Metadata["detectors"].([]interface{})
			if len(detectors) != tc.detectors {
				t.Errorf("detectors = %v, want %d", detectors, tc.detectors)
			}
			for _, d := range detectors {
				if d != "secrets.aws_access_key" {
					t.Errorf("detector %v", d)
				}
			}
		})
	}
}
