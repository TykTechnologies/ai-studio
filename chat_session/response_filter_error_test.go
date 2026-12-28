package chat_session

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// sentQueue records what the session sends to the user.
type sentQueue struct {
	MessageQueue
	sent, errors []string
}

func (q *sentQueue) PublishMessage(_ context.Context, m *ChatResponse) error {
	q.sent = append(q.sent, m.Payload)
	return nil
}

func (q *sentQueue) PublishStream(_ context.Context, b []byte) error {
	q.sent = append(q.sent, string(b))
	return nil
}

func (q *sentQueue) PublishError(_ context.Context, err error) error {
	q.errors = append(q.errors, err.Error())
	return nil
}

// forbiddenFlagger flags text that contains FORBIDDEN.
type forbiddenFlagger struct{}

func (forbiddenFlagger) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (forbiddenFlagger) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	v := guardrails.Verdict{}
	for _, s := range in.Segments {
		if strings.Contains(s.Text, "FORBIDDEN") {
			v.Flagged = true
			v.Findings = append(v.Findings, guardrails.Finding{Detector: "forbidden", Score: 1, SegmentIndex: s.Index})
		}
	}
	return v, nil
}

var registerForbidden sync.Once

// A response guardrail runs although a script filter listed before it failed,
// for a buffered and a streamed chat answer. A failing script alone still lets
// the answer through.
func TestChatResponseFilterError_FiltersAfterItStillRun(t *testing.T) {
	prev := engine.Registered()
	t.Cleanup(func() { engine.Register(prev) })
	engine.Register(func(script []byte, _ *engine.ScriptInput, _ services.ServiceInterface) (*engine.ScriptOutput, error) {
		if string(script) == "blocks" {
			return &engine.ScriptOutput{Block: true, Message: "blocked by script"}, nil
		}
		return nil, errors.New("script timed out")
	})
	script := func(s string) *models.Filter {
		return &models.Filter{ID: 5, Name: s, Kind: models.FilterKindScript, Script: []byte(s), ResponseFilter: true}
	}
	guardrail := &models.Filter{ID: 77, Name: "forbidden", Kind: models.FilterKindGuardrail, ResponseFilter: true, Config: models.JSONMap{
		"provider":  "test_forbidden_answer",
		"detectors": []any{map[string]any{"name": "forbidden"}},
		"on_detect": guardrails.ActionBlock,
		"stream":    map[string]any{"evaluate_every_chars": 1},
	}}
	registerForbidden.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_forbidden_answer", DisplayName: "forbidden", OpenDetectors: true})
		guardrails.RegisterFactory("test_forbidden_answer", func(guardrails.Config) (guardrails.Provider, error) { return forbiddenFlagger{}, nil })
	})
	const forbidden = "a FORBIDDEN answer"

	for name, tc := range map[string]struct {
		filters []*models.Filter
		answer  string
		blocked bool
	}{
		"guardrail blocks":     {[]*models.Filter{script("fails"), guardrail}, forbidden, true},
		"script blocks":        {[]*models.Filter{script("fails"), script("blocks")}, "hello", true},
		"guardrail passes":     {[]*models.Filter{script("fails"), guardrail}, "hello", false},
		"only a failed script": {[]*models.Filter{script("fails")}, forbidden, false},
	} {
		for _, streamed := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/buffered", true: "/streamed"}[streamed], func(t *testing.T) {
				cs := newThinkingFixture(t).session
				q := &sentQueue{MessageQueue: cs.queue}
				cs.queue, cs.filters = q, tc.filters
				if streamed {
					// Two chunks, FORBIDDEN cut in half between them.
					half := len(tc.answer) / 2
					err := cs.streamingFunc(context.Background(), []byte(tc.answer[:half]))
					if err == nil {
						err = cs.streamingFunc(context.Background(), []byte(tc.answer[half:]))
					}
					if tc.blocked {
						assert.ErrorContains(t, err, "streaming blocked by filter")
					} else {
						assert.NoError(t, err)
					}
				} else {
					_, err := cs.HandleLLMResponse(&LLMResponseWrapper{Response: &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: tc.answer}}}})
					require.NoError(t, err)
					assert.Equal(t, tc.blocked, len(q.errors) == 1)
				}
				if tc.blocked {
					assert.NotContains(t, strings.Join(q.sent, ""), tc.answer)
				} else {
					assert.Equal(t, tc.answer, strings.Join(q.sent, ""))
				}
			})
		}
	}
}
