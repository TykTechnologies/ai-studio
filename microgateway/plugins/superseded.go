package plugins

import (
	"context"
	"encoding/json"
	"time"

	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog/log"
)

// supersededPluginIDs are the manifest ids of plugins whose function the
// gateway has built in, with what replaces them. Their hooks are skipped: a
// Rate Limiter plugin still attached to an LLM would otherwise count every
// request a second time beside the built-in rate limiting (TAS-50). Edges
// older than this release run the plugin as before.
var supersededPluginIDs = map[string]string{
	"com.tyk.rate-limiter": "the built-in rate limiting (rules in the LLM Editor's Rate limits drawer, storage under Settings > Rate limiting)",
}

// manifestCallTimeout bounds the manifest call made when a plugin loads.
const manifestCallTimeout = 5 * time.Second

// supersededByBuiltin reports whether the loaded plugin's manifest names a
// superseded plugin, and logs the deprecation warning once for this load.
// A plugin without a manifest (or one that cannot be read) is not.
func supersededByBuiltin(client pb.PluginServiceClient, pluginID uint, name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), manifestCallTimeout)
	defer cancel()
	resp, err := client.GetManifest(ctx, &pb.GetManifestRequest{})
	if err != nil || !resp.GetSuccess() || resp.GetManifestJson() == "" {
		return false
	}
	var manifest struct {
		ID string `json:"id"`
	}
	if json.Unmarshal([]byte(resp.GetManifestJson()), &manifest) != nil {
		return false
	}
	replacement, ok := supersededPluginIDs[manifest.ID]
	if !ok {
		return false
	}
	log.Warn().Uint("plugin_id", pluginID).Str("plugin_name", name).Str("manifest_id", manifest.ID).
		Msgf("Plugin %s is deprecated and its hooks are skipped on this gateway: %s replaces it. Remove it from its LLMs.", manifest.ID, replacement)
	return true
}
