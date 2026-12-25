package api

import "github.com/TykTechnologies/midsommar/v2/models"

// portalAppSecret is the key secret a non-admin response (the portal,
// /common) may carry for an App: its owner sees it again, as portal App
// keys are shown; an agent's is never shown again after its registration
// returned it, once (znqr.70). Every non-admin route that answers with an
// App's credential secret goes through it.
func portalAppSecret(app *models.App, credential *models.Credential) string {
	if app == nil || credential == nil || app.IsAgent() {
		return ""
	}
	return credential.Secret
}
