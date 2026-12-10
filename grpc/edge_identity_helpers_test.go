package grpc

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/edge_management"
)

// edgeCtx is the context the auth interceptor hands a handler for an edge
// authenticated for namespace (the legacy shared token: "default").
func edgeCtx(namespace string) context.Context {
	return EdgeContext(context.Background(), namespace)
}

// tokenCtx is edgeCtx for the namespace a token for ns is for on server:
// "default" in CE, ns itself in Enterprise.
func tokenCtx(server *ControlServer, ns string) context.Context {
	return edgeCtx(models.CanonicalNamespace(server.edgeManagementService.GetNamespaceForEdge(ns)))
}

// requestCtx is edgeCtx for the namespace a token issued for ns has in this
// build: "default" in CE, ns itself in Enterprise. For tests whose
// requests name ns.
func requestCtx(ns string) context.Context {
	return edgeCtx(models.CanonicalNamespace(edge_management.NewService(nil).GetNamespaceForEdge(ns)))
}
