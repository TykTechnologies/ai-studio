package proxy

import (
	"bytes"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
)

// scriptEditNotApplied is the reason code of a script filter's edit of the
// messages that has no way into the request: on the log line, in the
// compliance event and in the error the client gets.
const scriptEditNotApplied = "script_edit_not_applied"

// writeScriptMessages writes the messages a script returned into body, which
// view was read from: in place, or by rebuilding the body. It fails when the
// format takes no such change, and when the body would still hold a text that
// the script was shown and did not return. Messages that were only added are
// lost on some formats without an error.
func (p *Proxy) writeScriptMessages(r *http.Request, format string, view *scriptMessages, messages []map[string]interface{}, body []byte) ([]byte, error) {
	out, err := view.apply(messages, body)
	if !errors.Is(err, errNotInPlace) {
		return out, err
	}
	if out, err = view.rebuild(p.messageReconstructorRegistry, messages, body); err != nil {
		return nil, err
	}
	taken := view.taken(messages)
	if len(taken) == 0 {
		return out, nil
	}
	after := view
	if !bytes.Equal(out, body) {
		base, err := p.messageExtractorRegistry.Extract(format, r, out)
		if err != nil {
			return nil, err
		}
		if after = p.readScriptMessages(r, format, out, base); after.unreadable != "" {
			return nil, errors.New("the changed request could not be read back")
		}
	}
	left := map[string]int{}
	for _, m := range after.messages {
		left[m.text]++
	}
	for _, m := range messages {
		if text, ok := m["content"].(string); ok {
			left[text]--
		}
	}
	for _, i := range taken {
		if left[view.messages[i].text] > 0 {
			return nil, errEditLost(i)
		}
	}
	return out, nil
}

// taken lists the messages of the view whose text a script did not return.
func (v *scriptMessages) taken(messages []map[string]interface{}) (taken []int) {
	returned := map[string]int{}
	for _, m := range messages {
		if text, ok := m["content"].(string); ok {
			returned[text]++
		}
	}
	for i, m := range v.messages {
		if returned[m.text]--; returned[m.text] < 0 && m.text != "" {
			taken = append(taken, i)
		}
	}
	return taken
}

// errEditLost says that the script's change to the message of this index is
// not in the request.
type errEditLost int

func (errEditLost) Error() string { return "the request can't take the change" }

// noteEditNotApplied logs, for the owner of the script, that filter's change
// to the messages could not be written into the request, and whether the
// request was sent all the same (log-only mode). Nothing in it is text of the
// request.
func noteEditNotApplied(r *http.Request, llm *models.LLM, filter *models.Filter, format string, view *scriptMessages, messages []map[string]interface{}, cause error, sent bool) {
	line := log.Warn().Ctx(r.Context()).
		Str("reason", scriptEditNotApplied).
		Str("filter_name", filter.Name).Uint("filter_id", filter.ID).
		Str("llm", llm.Name).Uint("llm_id", llm.ID).
		Uint("app_id", contextAppID(r)).
		Str("request_id", filterRequestID(r)).
		Str("format", format).Str("path", r.URL.Path).
		Int("messages_shown", len(view.messages)).Int("messages_returned", len(messages)).
		Bool("request_sent", sent)
	var lost errEditLost
	index := -1
	if errors.As(cause, &lost) {
		index = int(lost)
	} else if taken := view.taken(messages); len(taken) > 0 {
		index = taken[0]
	}
	if index >= 0 {
		line = line.Int("message_index", index).Str("message_role", scriptRoleName(view.messages[index].role))
	}
	if sent {
		line.Msg("a log-only filter script changed messages in a way that can't be written into this request; the request was sent unchanged")
		return
	}
	line.Msg("a filter script changed messages in a way that can't be written into this request; the request was refused")
}

// editNotApplied is what a script filter whose edit can't be applied does to
// the request: block it, with an event that names the reason.
func editNotApplied(r *http.Request, filter *models.Filter) *scripting.ScriptOutput {
	return &scripting.ScriptOutput{
		Block:      true,
		Message:    "the request was not sent",
		ReasonCode: scriptEditNotApplied,
		Reason:     "the filter's script changed messages in a way that can't be written into this kind of request",
		ComplianceEvents: []scripting.ComplianceEventOutput{
			scripting.NotAppliedEvent(filter, scriptEditNotApplied, filterRequestID(r)),
		},
	}
}
