package codex

import (
	"encoding/json"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

type fragment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Contents string `json:"contents"`
}

type fragments struct {
	EnterpriseManaged []fragment `json:"enterprise_managed"`
}

// Bundle is the answer of a configuration server ({base_url}/codex/config/bundle)
// with the served files among files. id and name show up in the client as the
// source of the settings. A policy with nothing to serve, such as one whose
// settings are all in the machine's file, is an entry without settings. The
// empty bundle, which has no id, is the answer when no policy applies: the
// client does not start on a 404.
func Bundle(id, name string, files []emit.File) ([]byte, error) {
	var out struct {
		Config       fragments `json:"config_toml"`
		Requirements fragments `json:"requirements_toml"`
	}
	out.Config.EnterpriseManaged = []fragment{}
	out.Requirements.EnterpriseManaged = []fragment{}
	for _, f := range files {
		part := fragment{ID: id, Name: name, Contents: f.Content}
		switch f.Name {
		case ServedConfigFile:
			out.Config.EnterpriseManaged = append(out.Config.EnterpriseManaged, part)
		case ServedRequirementsFile:
			out.Requirements.EnterpriseManaged = append(out.Requirements.EnterpriseManaged, part)
		}
	}
	if id != "" && len(out.Config.EnterpriseManaged)+len(out.Requirements.EnterpriseManaged) == 0 {
		out.Config.EnterpriseManaged = append(out.Config.EnterpriseManaged,
			fragment{ID: id, Name: name, Contents: "# This policy has no settings to serve.\n"})
	}
	return json.Marshal(out)
}
