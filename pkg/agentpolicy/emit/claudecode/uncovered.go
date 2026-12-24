package claudecode

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// uncovered are the settings the pinned schema lacks or has an old form of,
// with the checks that the client makes. An invalid value there can cost
// more than the setting: with a bad allowedProviders the client does not
// start, with a bad gatewayInternalNetworks nobody can sign in.
var uncovered = []emit.Uncovered{
	{Setting: "allowedProviders", Check: checkProviders},
	{Setting: "gatewayInternalNetworks", Check: checkNetworks},
	{Setting: "managedSourcesBehavior", Check: oneOf("first-wins", "merge")},
	{Setting: "deniedModels", Check: func(v any) error { _, err := texts(v); return err }},
	{Setting: "availableModelsMatch", Check: oneOf("prefix", "exact")},
	{Setting: "managedMcpServers", Check: checkServers},
	{Setting: "sandbox.allowNestedUserNamespaces", Check: checkOff},
	{Setting: "sandbox.allowNewRepositories", Check: checkOff},
}

func checkOff(v any) error {
	if v != false {
		return fmt.Errorf("must be false")
	}
	return nil
}

// checkDenied checks deniedMcpServers, which has a name the schema refuses.
func checkDenied(v any) error {
	list, ok := v.([]any)
	if !ok {
		return fmt.Errorf("must be a list")
	}
	for _, e := range list {
		entry, _ := e.(map[string]any)
		if len(entry) != 1 {
			return fmt.Errorf("an entry must have exactly one key")
		}
		for key, value := range entry {
			var err error
			switch key {
			case "serverName", "serverUrl":
				if s, ok := value.(string); !ok || s == "" || strings.TrimSpace(s) != s {
					err = fmt.Errorf("must be a string without space around it")
				}
			case "serverCommand":
				_, err = texts(value)
			default:
				err = fmt.Errorf("unknown key")
			}
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	return nil
}

// texts is a list with at least one string, none of them empty.
func texts(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, fmt.Errorf("must be a list of strings, not empty")
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, ok := e.(string)
		if !ok || s == "" {
			return nil, fmt.Errorf("must be a list of strings, none of them empty")
		}
		out = append(out, s)
	}
	return out, nil
}

func oneOf(values ...string) func(any) error {
	return func(v any) error {
		if s, ok := v.(string); !ok || !slices.Contains(values, s) {
			return fmt.Errorf("must be one of %s", strings.Join(values, ", "))
		}
		return nil
	}
}

func checkProviders(v any) error {
	list, err := texts(v)
	if err != nil {
		return err
	}
	known := oneOf("anthropic", "bedrock", "vertex", "foundry", "anthropicAws", "anthropicGoogleCloud", "mantle", "customEndpoint", "gateway")
	for _, p := range list {
		if err := known(p); err != nil {
			return fmt.Errorf("%q: %w", p, err)
		}
	}
	return nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// notInternal are the blocks the client does not take as an organization's
// public address space.
var notInternal = func() []netip.Prefix {
	out := []netip.Prefix{cgnat}
	for _, s := range []string{
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "169.254.0.0/16", // private
		"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", // documentation
		"198.18.0.0/15", "192.0.0.0/24", // used locally by VPN and NAT64 clients
		"0.0.0.0/8", "192.88.99.0/24", "224.0.0.0/4", "240.0.0.0/4", // reserved
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func checkNetworks(v any) error {
	list, err := texts(v)
	if err != nil {
		return err
	}
	if len(list) > 4 {
		return fmt.Errorf("at most four networks, not %d", len(list))
	}
	var seen []netip.Prefix
	for _, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p != p.Masked() {
			return fmt.Errorf("%q is not an IPv4 block between /8 and /32 with a clean network address", s)
		}
		for _, o := range notInternal {
			if p.Overlaps(o) {
				return fmt.Errorf("%s overlaps %s: list only public address space of your organization; private addresses work without it", p, o)
			}
		}
		for _, o := range seen {
			if p.Overlaps(o) {
				return fmt.Errorf("%s and %s overlap", o, p)
			}
		}
		seen = append(seen, p)
	}
	return nil
}

func checkServers(v any) error {
	servers, ok := v.(map[string]any)
	if !ok || len(servers) == 0 {
		return fmt.Errorf("must be an object with at least one server")
	}
	for name, s := range servers {
		if !serverName.MatchString(name) {
			return fmt.Errorf("server name %q", name)
		}
		server, _ := s.(map[string]any)
		u, _ := server["url"].(string)
		if server["type"] != "http" || !strings.HasPrefix(u, "https://") || strings.Contains(u, "${") || len(server) != 2 {
			return fmt.Errorf("%s: must be an http server with an https URL", name)
		}
	}
	return nil
}
