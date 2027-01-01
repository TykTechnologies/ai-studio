package vendorusage

import "github.com/TykTechnologies/midsommar/v2/models"

// Product says which agent a product of a vendor is (VendorUsageDay.Product).
type Product struct {
	// AgentType is empty if the vendor doesn't say with which program.
	AgentType string
	// Detected: the gateway knows the agent's calls.
	Detected bool
	// Feature is the part of the product that was used, if the vendor says it.
	Feature string
}

// products are all that the connectors store, without models.VendorCostProducts.
var products = map[string]Product{
	anthropicProduct: {AgentType: models.AgentTypeClaudeCode, Detected: true},
	chatGPTProduct:   {AgentType: models.AgentTypeCodex, Detected: true},
	grokProduct:      {AgentType: models.AgentTypeGrokBuild},
	openAIProduct:    {},
	copilotProduct:   {AgentType: models.AgentTypeCopilot},
	// See copilotFlags.products.
	copilotProduct + "_agent":         {AgentType: models.AgentTypeCopilot, Feature: "agent mode"},
	copilotProduct + "_app":           {AgentType: models.AgentTypeCopilot, Feature: "Copilot app"},
	copilotProduct + "_byok":          {AgentType: models.AgentTypeCopilot, Feature: "own model key"},
	copilotProduct + "_chat":          {AgentType: models.AgentTypeCopilot, Feature: "chat"},
	copilotProduct + "_cli":           {AgentType: models.AgentTypeCopilot, Feature: "Copilot CLI"},
	copilotProduct + "_cloud_agent":   {AgentType: models.AgentTypeCopilot, Feature: "cloud agent"},
	copilotProduct + "_code_review":   {AgentType: models.AgentTypeCopilot, Feature: "code review"},
	copilotProduct + "_vscode_agents": {AgentType: models.AgentTypeCopilot, Feature: "agents in VS Code"},
}

// ProductByName returns a product that the connectors store, and false for any
// other.
func ProductByName(name string) (Product, bool) {
	p, ok := products[name]
	return p, ok
}
