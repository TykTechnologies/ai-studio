//go:build enterprise
// +build enterprise

package projectse2e

import (
	// What the enterprise microgateway main registers
	// (microgateway/cmd/microgateway/main_enterprise.go): the filter engine
	// and plugin security.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/filters"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/plugin_security"

	// Enterprise builds of the Studio control server need the enterprise
	// edge management service (multi-tenant namespaces) registered.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/edge_management"
	// ... and Studio's services, the group access service.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/group_access"
	// ... and the native token auth validator (TAS-51), as the enterprise
	// microgateway main registers it.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/tokenauth/edge"
	// ... and Studio's own token auth service, which validates Workload
	// Authorization Grants and registers their agents (TAS-154).
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/tokenauth/studio"
)
