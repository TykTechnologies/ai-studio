package agentintegrity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/bypassfindings"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// capPerHour is how many notifications of one kind a user gets in a UTC hour.
	// The rest are counted in one more.
	capPerHour   = 10
	bodyTemplate = "integrity_alert.tmpl"
)

// kind is what a notification is about.
type kind struct {
	notifications.HourlyCap
	page string
}

var (
	alerts = kind{notifications.HourlyCap{
		PerHour:      capPerHour,
		Kind:         "integrity alert",
		Type:         "integrity_alert",
		CountedType:  "integrity_alert_overflow",
		Prefix:       "integrity_alert",
		CountedTitle: "Integrity alert (counted in the summary)",
		SummaryTitle: "More integrity alerts",
		SummaryText:  "%d more integrity alerts of coding agents since %s UTC. Open the list to see them all.",
	}, page}
	findings = kind{notifications.HourlyCap{
		PerHour:      capPerHour,
		Kind:         "bypass finding",
		Type:         "bypass_finding",
		CountedType:  "bypass_finding_overflow",
		Prefix:       "bypass_finding",
		CountedTitle: "Bypass finding (counted in the summary)",
		SummaryTitle: "More bypass findings",
		SummaryText:  "%d more findings of coding agents used around the gateway or its policy since %s UTC. Open the list to see them all.",
	}, bypassfindings.Page}
)

// Mailer emails a recorded notification to its user, if they want emails
// (services.NotificationService.EmailOne).
type Mailer interface {
	EmailOne(n *models.Notification) error
}

// Notifications tells the administrators about integrity alerts and bypass
// findings: users with IsAdmin who want notifications, whatever RBAC role others
// have. It is a handler of the governance outbox. Emails go through a queue of their
// own, so a mail server that hangs or fails is no matter for the event.
type Notifications struct {
	db   *gorm.DB
	tmpl *template.Template
	now  func() time.Time
	mail *notifications.EmailQueue // nil without email
	send Mailer
}

// NewNotifications returns the handler, without emails if mailer is nil. It fails
// when the template of the text, which a deployment can replace, does not parse.
func NewNotifications(db *gorm.DB, mailer Mailer) (*Notifications, error) {
	src, err := templates.Read(bodyTemplate)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", bodyTemplate, err)
	}
	tmpl, err := template.New(bodyTemplate).Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", bodyTemplate, err)
	}
	n := &Notifications{db: db, tmpl: tmpl, now: time.Now}
	if mailer != nil {
		n.send, n.mail = mailer, notifications.NewEmailQueue(notifications.EmailQueueSize, notifications.EmailSendTimeout)
	}
	return n, nil
}

// Stop stops the emails. Those still queued are not sent.
func (n *Notifications) Stop() {
	if n != nil && n.mail != nil {
		n.mail.Stop()
	}
}

// Handle is a governanceoutbox.Handler. An event that comes again notifies only
// whom it did not notify before.
func (n *Notifications) Handle(ctx context.Context, e eventbridge.Event) error {
	var k kind
	var title, body, to string
	var err error
	switch e.Topic {
	case agentgovernance.TopicIntegrityAlertOpened:
		var ev agentgovernance.IntegrityAlertV2
		if err := json.Unmarshal(e.Payload, &ev); err != nil {
			return fmt.Errorf("decode integrity alert event %s: %w", e.ID, err)
		}
		k, to = alerts, link(ev.AlertID)
		title, body, err = n.text(ev)
	case agentgovernance.TopicBypassFindingOpened:
		var ev agentgovernance.BypassFindingV1
		if err := json.Unmarshal(e.Payload, &ev); err != nil {
			return fmt.Errorf("decode bypass finding event %s: %w", e.ID, err)
		}
		k, to = findings, bypassfindings.Link(ev.FindingID)
		title, body, err = n.findingText(ev)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	admins, err := notifications.Administrators(n.db.WithContext(ctx))
	if err != nil {
		return err
	}
	var failed []error
	for _, id := range admins {
		m := &models.Notification{NotificationID: k.Prefix + ":" + e.ID + ":" + strconv.FormatUint(uint64(id), 10),
			UserID: id, Type: k.Type, Title: title, Content: body, Link: to, SentAt: n.now().UTC()}
		created, err := k.Store(n.db.WithContext(ctx), m, k.page)
		if err != nil {
			failed = append(failed, fmt.Errorf("notify user %d of event %s: %w", id, e.ID, err))
			continue
		}
		if created != nil && n.mail != nil {
			n.mail.Add(created.NotificationID, created.UserID, func() error { return n.send.EmailOne(created) })
		}
	}
	return errors.Join(failed...)
}

// fact is a line of the text.
type fact struct{ Label, Value string }

var (
	// writtenOut is a character as contextledger.VisibleName writes it out, and inBraces
	// as a notification has it, where <U+202E> would be a tag.
	writtenOut = regexp.MustCompile(`<(U\+[0-9A-F]{4,6})>`)
	inBraces   = regexp.MustCompile(`\{U\+[0-9A-F]{4,6}\}`)
)

// show is a name as a notification can have it, which is plain text. Each name is
// cleaned on its own, so that none can take a part of the text around it along.
func show(name string) string {
	out := services.PlainText(agentgovernance.DisplayName(writtenOut.ReplaceAllString(name, "{$1}")))
	// What is written out must not keep a link from being found.
	bare := strings.TrimSpace(inBraces.ReplaceAllString(out, ""))
	if plain := services.PlainText(bare); plain != bare {
		out = plain
	}
	if out != "" || name == "" {
		return out
	}
	return "(a name of nothing but markup)"
}

// text is the title and the text about an event. All names go through show.
func (n *Notifications) text(ev agentgovernance.IntegrityAlertV2) (title, body string, err error) {
	file, hides := ev.Kind == string(models.IntegrityInstructionFile), contextledger.Hides(ev.Flags)
	tooMany := slices.Contains(ev.Flags, agentgovernance.FlagTooMany)
	var headline, advice string
	var facts []fact
	add := func(label, value string) {
		if value != "" {
			facts = append(facts, fact{label, value})
		}
	}
	switch {
	case tooMany:
		what := "tool definitions"
		if file {
			what = "instruction files"
		}
		title = fmt.Sprintf("Too many changed %s from App %d", what, ev.AppID)
		headline = fmt.Sprintf("App %d has more new or changed %s than one App can open alerts for in a day.", ev.AppID, what)
		if hides {
			headline += " Some of them hide text."
		}
		advice = "Further changes are counted and not listed one by one. Look into this App."
	case file:
		title = "Instruction file needs review: " + show(ev.Name)
		headline = "A coding agent was given an instruction file that needs an administrator's look."
		add("File", show(ev.Name))
		advice = "Approve this version if it is as it should be."
	default:
		tool := show(ev.Name)
		if ev.Name == "" {
			tool = "about the server"
		}
		title = "Tool definition needs review: " + tool
		headline = "A coding agent was given a tool definition that nobody approved."
		add("Tool", tool)
		add("MCP server", show(ev.Server))
		advice = "Approve this version if it is as it should be."
	}
	if hides && !tooMany {
		headline += " It has text that a reader does not see."
	}
	switch {
	case tooMany:
	case slices.Contains(ev.Flags, contextledger.FlagChanged):
		headline += " It changed during a session."
	case slices.Contains(ev.Flags, models.FlagMaybePasted):
		headline += " It changed during a session, but it may be a text that the user pasted."
	}
	add("Agent type", show(ev.AgentType))
	add("Namespace", show(ev.Namespace))
	if ev.AppID != 0 && !tooMany {
		add("App", strconv.FormatUint(uint64(ev.AppID), 10))
	}
	body, err = n.render(headline, facts, advice, ev.URL)
	return title, body, err
}

func (n *Notifications) render(headline string, facts []fact, advice, url string) (string, error) {
	var b bytes.Buffer
	if err := n.tmpl.Execute(&b, map[string]any{"Headline": headline, "Facts": facts, "Advice": advice, "URL": url}); err != nil {
		return "", fmt.Errorf("render %s: %w", bodyTemplate, err)
	}
	return strings.TrimSpace(b.String()), nil
}

// findingText is the title and the text about a bypass finding. The vendor's
// address or key is on the page only.
func (n *Notifications) findingText(ev agentgovernance.BypassFindingV1) (title, body string, err error) {
	var headline string
	switch models.BypassType(ev.Type) {
	case models.BypassNotOnGateway:
		title = "Coding agent used around the gateway"
		headline = "A vendor reports the use of a coding agent on a day on which the user made no call with it through the gateway."
	case models.BypassUnknownKey:
		title = "Unknown key at a vendor of coding agents"
		headline = "A vendor reports the use of a coding agent with a key or service account that no administrator has confirmed."
	case models.BypassUnverifiedPolicy:
		title = "Coding agent without a verified policy"
		headline = "A coding agent called the gateway without a verified managed policy."
	case models.BypassOldClient:
		title = "Coding agent with a version that is not allowed"
		headline = "A coding agent called the gateway with a version that the agent type catalog does not accept."
	default:
		title = "Coding agent may go around the gateway"
		headline = "A coding agent seems to be used around the gateway or its policy."
	}
	var facts []fact
	for _, f := range []fact{{"Vendor", show(ev.Vendor)}, {"Agent type", show(ev.AgentType)}} {
		if f.Value != "" {
			facts = append(facts, f)
		}
	}
	if ev.UserID != 0 {
		facts = append(facts, fact{"User", strconv.FormatUint(uint64(ev.UserID), 10)})
	}
	body, err = n.render(headline, facts, "The finding says who or which key it is, and what you can do.", ev.URL)
	return title, body, err
}
