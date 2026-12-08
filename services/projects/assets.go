package projects

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// PluginAssetID is the asset id of one plugin resource instance:
// "<plugin id>:<resource type slug>:<instance id>".
func PluginAssetID(pluginID uint, slug, instanceID string) string {
	return fmt.Sprintf("%d:%s:%s", pluginID, slug, instanceID)
}

// ParsePluginAssetID splits a plugin resource asset id (PluginAssetID). The
// instance id may itself contain colons.
func ParsePluginAssetID(id string) (pluginID uint, slug, instanceID string, err error) {
	parts := strings.SplitN(id, ":", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return 0, "", "", fmt.Errorf("%w: plugin resource %q is not <plugin id>:<resource type>:<instance id>", ErrValidation, id)
	}
	n, perr := strconv.ParseUint(parts[0], 10, 32)
	if perr != nil || n == 0 {
		return 0, "", "", fmt.Errorf("%w: plugin resource %q does not start with a plugin id", ErrValidation, id)
	}
	return uint(n), parts[1], parts[2], nil
}

// AssetUintID is the numeric id of an asset of any type but plugin_resource.
func AssetUintID(a Asset) (uint, error) {
	n, err := strconv.ParseUint(a.ID, 10, 32)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("%w: %s id %q is not an id", ErrValidation, a.Type, a.ID)
	}
	return uint(n), nil
}

// NormalizeAssets checks an asset set's shape (known types, well-formed
// ids), drops names and duplicates and sorts it by type and id, so two
// sets compare equal exactly when they hold the same assets. It does not
// look anything up: the host's asset validation does (Deps.ValidateAssets).
func NormalizeAssets(in []Asset) ([]Asset, error) {
	known := map[string]bool{}
	for _, t := range models.ProjectAssetTypes() {
		known[t] = true
	}
	seen := map[Asset]bool{}
	out := make([]Asset, 0, len(in))
	for _, a := range in {
		a = Asset{Type: strings.TrimSpace(a.Type), ID: strings.TrimSpace(a.ID)}
		if !known[a.Type] {
			return nil, fmt.Errorf("%w: unknown asset type %q", ErrValidation, a.Type)
		}
		if a.Type == models.ProjectAssetPluginResource {
			if _, _, _, err := ParsePluginAssetID(a.ID); err != nil {
				return nil, err
			}
		} else {
			n, err := AssetUintID(a)
			if err != nil {
				return nil, err
			}
			a.ID = strconv.FormatUint(uint64(n), 10) // "007" and "7" are one asset
		}
		if seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		if out[i].Type != models.ProjectAssetPluginResource {
			ni, _ := strconv.ParseUint(out[i].ID, 10, 32)
			nj, _ := strconv.ParseUint(out[j].ID, 10, 32)
			return ni < nj
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
