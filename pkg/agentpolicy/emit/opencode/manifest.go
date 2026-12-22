package opencode

import (
	"encoding/json"
	"errors"
	"net/url"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// manifestEnv names the token in the manifest. The user need not set it.
const manifestEnv = "TYK_AI_TOKEN"

// Manifest is the answer at {Studio}/.well-known/opencode, for in.AgentSlug
// and in.StudioURL. OpenCode runs the token helper once, when the user signs
// in there, and then fetches settingsURL with that token, which answers with
// ServedSettingsFile. Anyone can read the manifest, so it holds no policy.
func Manifest(in emit.Input, settingsURL string) ([]byte, error) {
	helper, err := emit.TokenCommand(in)
	if err != nil {
		return nil, err
	}
	// OpenCode sends the token there.
	u, err := url.Parse(settingsURL)
	if err != nil || u.User != nil || u.Host == "" || u.Scheme != "https" && !(u.Scheme == "http" && emit.Loopback(u.Hostname())) {
		return nil, errors.New("the URL of the served settings must use https and have no credentials")
	}
	if placeholder(settingsURL) != "" {
		return nil, errors.New("the URL of the served settings must not have one of OpenCode's variables")
	}
	return json.Marshal(settings{
		"auth": settings{"command": []string(helper), "env": manifestEnv},
		"remote_config": settings{
			"url":     settingsURL,
			"headers": settings{"Authorization": "Bearer {env:" + manifestEnv + "}"},
		},
	})
}
