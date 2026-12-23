package opencode

import (
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strings"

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
	// OpenCode sends the token there, so it must be a route of Studio.
	// TokenCommand has checked Studio's URL. An escaped character is refused
	// because OpenCode's variables have some.
	u, err := url.Parse(settingsURL)
	if err != nil || !strings.HasPrefix(settingsURL, strings.TrimSuffix(in.StudioURL, "/")+"/") ||
		path.Clean(u.Path) != u.Path || u.EscapedPath() != u.Path {
		return nil, errors.New("the URL of the served settings must be below Studio's base URL, with no empty, . or .. segment and no escaped character")
	}
	if u.RawQuery != "" || u.ForceQuery || strings.Contains(settingsURL, "#") {
		return nil, errors.New("the URL of the served settings must have no query or fragment")
	}
	return json.Marshal(settings{
		"auth": settings{"command": []string(helper), "env": manifestEnv},
		"remote_config": settings{
			"url":     settingsURL,
			"headers": settings{"Authorization": "Bearer {env:" + manifestEnv + "}"},
		},
	})
}
