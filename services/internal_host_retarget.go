package services

import (
	"encoding/base64"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/data_session"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/universalclient"
)

// An asset's "Allow internal host" switch exempts its own hosts (netguard
// .ExemptionFor), so it must not follow the asset to new hosts (C-M6): a
// write that changes them clears the switch unless an administrator sets
// it again in the same write. The API refuses such a write by anyone else
// (allowInternalHostUpdate); every other writer (the plugin service API,
// object hooks, submissions and rollbacks) clears it.

// internalHostTargets are the targets of obj's switch (netguard
// .ExemptionFor: URLs, "host:port" or hosts). ok is false for an object
// without the switch.
func internalHostTargets(obj any) ([]string, bool) {
	switch o := obj.(type) {
	case *models.LLM:
		return []string{switches.UpstreamEndpoint(o)}, true
	case *models.Tool:
		return []string{toolBaseURL(o.OASSpec)}, true
	case *models.Datasource:
		return data_session.ConnectionTargets(o.DBConnString), true
	case *models.Embedder:
		return []string{o.Endpoint}, true
	case *models.Plugin:
		// The hosts of the URLs in its command and OCI reference.
		return append(netguard.CommandExemption(true, o.Command).Hosts(),
			netguard.CommandExemption(true, o.OCIReference).Hosts()...), true
	}
	return nil, false
}

// toolBaseURL is the server a tool's spec (stored base64-encoded, or plain)
// names.
func toolBaseURL(spec string) string {
	if decoded, err := base64.StdEncoding.DecodeString(spec); err == nil {
		return universalclient.SpecBaseURL(decoded)
	}
	return universalclient.SpecBaseURL([]byte(spec))
}

// InternalHostRetargeted reports whether after (an LLM, tool, datasource,
// embedder or plugin) has other hosts than before, the same asset before
// the write. Objects of other types, or of different types, report false.
func InternalHostRetargeted(before, after any) bool {
	b, ok := internalHostTargets(before)
	if !ok {
		return false
	}
	a, ok := internalHostTargets(after)
	return ok && targetsDiffer(b, a)
}

// targetsDiffer reports whether two target lists exempt other hosts. A
// target with no host known here ($SECRET/ or $ENV/ reference, resolved
// only when the asset is called) could name any host, so then any change
// to the text counts.
func targetsDiffer(before, after []string) bool {
	if !slices.Equal(netguard.ExemptionFor(true, before...).Hosts(), netguard.ExemptionFor(true, after...).Hosts()) {
		return true
	}
	return (opaqueTarget(before) || opaqueTarget(after)) && !slices.Equal(before, after)
}

func opaqueTarget(targets []string) bool {
	for _, t := range targets {
		if strings.TrimSpace(t) != "" && len(netguard.ExemptionFor(true, t).Hosts()) == 0 {
			return true
		}
	}
	return false
}

// GuardrailInternalHostRetargeted is InternalHostRetargeted for a guardrail
// filter's config: the hosts of its connection's URL values, and its
// $SECRET/ or $ENV/ references, which are resolved before the exemption is
// built and so could name any host. Fields the provider marks Secret (keys)
// are left out, so rotating a key keeps the switch.
func GuardrailInternalHostRetargeted(before, after map[string]interface{}) bool {
	return targetsDiffer(guardrailTargets(before), guardrailTargets(after))
}

func guardrailTargets(raw map[string]interface{}) []string {
	cfg, err := guardrails.ParseConfig(raw)
	if err != nil {
		return nil
	}
	var targets []string
	for field, v := range cfg.Connection {
		if strings.Contains(v, "://") || (secrets.IsReference(v) && !guardrailKeyField(cfg.Provider, field)) {
			targets = append(targets, v)
		}
	}
	slices.Sort(targets)
	return targets
}

// guardrailKeyField reports whether the provider's catalog marks field
// Secret (an API key). A field or provider the catalog does not know may
// hold an endpoint, so it is not a key here.
func guardrailKeyField(provider, field string) bool {
	spec, ok := guardrails.ProviderSpec(provider)
	if !ok {
		return false
	}
	for _, f := range spec.ConnectionFields {
		if f.Name == field {
			return f.Secret
		}
	}
	return false
}

// ClearAllowInternalHostIfRetargeted switches after's "Allow internal host"
// off when it is on and after has other hosts than before. Objects without
// the switch are left alone. It reports whether it cleared the switch.
func ClearAllowInternalHostIfRetargeted(before, after any) bool {
	if !InternalHostRetargeted(before, after) {
		return false
	}
	switch a := after.(type) {
	case *models.LLM:
		return clearSwitch(&a.AllowInternalHost)
	case *models.Tool:
		return clearSwitch(&a.AllowInternalHost)
	case *models.Datasource:
		return clearSwitch(&a.AllowInternalHost)
	case *models.Embedder:
		return clearSwitch(&a.AllowInternalHost)
	case *models.Plugin:
		return clearSwitch(&a.AllowInternalHost)
	}
	return false
}

func clearSwitch(on *bool) bool {
	was := *on
	*on = false
	return was
}
