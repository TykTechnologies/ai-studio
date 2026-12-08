package services

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SendTemplateEmail mails a rendered template to an address with no
// account and records nothing in-app; the project invite template renders
// both forms (an account, an address).
func TestSendTemplateEmail_ProjectInvite(t *testing.T) {
	db := setupTestDBForCredentials(t)
	mailer := &captureMailer{}
	ns := NewNotificationService(db, "studio@example.test", "localhost", 25, "u", "p", mailer)
	data := map[string]interface{}{
		"ProjectName": "Apollo", "BudgetCode": "APL-1", "InviterName": "Ada",
		"ExpiresAt": time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC), "PortalURL": "https://studio.example.test/portal/projects",
		"HasAccount": false, "InviteeName": "",
	}
	require.NoError(t, ns.SendTemplateEmail("new@example.test", "Project invite: Apollo", "project_invite.tmpl", data))
	require.Len(t, mailer.bodies, 1)
	body := mailer.bodies[0]
	assert.Contains(t, body, `Ada invited you to join the project "Apollo" (budget code APL-1)`)
	assert.Contains(t, body, "December 22, 2026")
	assert.Contains(t, body, "Sign in to the portal with this email address")
	assert.Contains(t, body, "https://studio.example.test/portal/projects")
	assert.Empty(t, ns.GetNotifications(), "no in-app record")

	data["HasAccount"], data["InviteeName"] = true, "Bea"
	require.NoError(t, ns.SendTemplateEmail("bea@example.test", "Project invite: Apollo", "project_invite.tmpl", data))
	require.Len(t, mailer.bodies, 2)
	assert.Contains(t, mailer.bodies[1], "Dear Bea,")
	assert.Contains(t, mailer.bodies[1], "Review it under Projects in the portal")
	assert.Error(t, ns.SendTemplateEmail("", "x", "project_invite.tmpl", data))

	// Without a mail service nothing is sent and nothing fails.
	assert.NoError(t, NewNotificationService(db, "", "", 0, "", "", nil).SendTemplateEmail("x@example.test", "x", "project_invite.tmpl", data))
}

// A template that does not render is an error and sends nothing.
func TestSendTemplateEmail_UnknownTemplate(t *testing.T) {
	db := setupTestDBForCredentials(t)
	mailer := &captureMailer{}
	ns := NewNotificationService(db, "studio@example.test", "localhost", 25, "u", "p", mailer)

	err := ns.SendTemplateEmail("new@example.test", "x", "no_such_template.tmpl", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "error rendering template")
	assert.Empty(t, mailer.bodies, "nothing sent")
}
