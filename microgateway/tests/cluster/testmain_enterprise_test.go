//go:build enterprise
// +build enterprise

package cluster

import (
	// Enterprise builds of the Studio control server need the enterprise
	// edge management service (multi-tenant namespaces) registered.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/edge_management"

	// The control plane's SyncCredentials handler (full credential sync),
	// for the credential sync and credential.changed end-to-end tests.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/credential_sync"

	// The assembled edge gateway (tracing_e2e_test.go) needs what the
	// enterprise microgateway main registers: the filter engine and the
	// plugin security service.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/filters"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/plugin_security"
)
