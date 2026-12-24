package ledger

import (
	"cmp"
	"maps"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// Which MCP tools are defined and never called. A session with its raw rows
// tells it of each tool, a rollup of each server.

// mcpTool is what the definitions of an MCP tool, or of all tools of a server,
// took.
type mcpTool struct {
	Name   string // for a whole server, Server
	Server string
	Called bool
	Defs   []models.LedgerUsage // by LLM, model and currency
}

// vendorRun are what contextledger.MCPServer makes of the tools "mcp" and
// "mcp_toolset", which stand for servers the vendor connects to. The calls to
// them have other names, so whether they are used is not known.
var vendorRun = map[string]bool{"mcp": true, "toolset": true}

// mcpTools are the MCP tools defined in the covered calls of a session, by name.
// A namespace is one too, called when any of its tools is. each, when it is not
// nil, is called for every definition in every call.
func (l sessionLedger) mcpTools(each func(r *models.LLMChatRecord, b *block, server string)) []mcpTool {
	found := mcpTools{}
	for _, r := range l.records {
		c := l.of[r]
		if c == nil {
			continue
		}
		blocks, split, costs := l.divide(c, r, l.price(r))
		for i, b := range blocks {
			if b.Kind != contextledger.KindToolDef {
				continue
			}
			server := contextledger.MCPServer(b.Name)
			if server == "" || vendorRun[server] {
				continue
			}
			if each != nil {
				each(r, b, server)
			}
			u := models.LedgerUsage{CategoryID: b.CategoryID, Tool: server, LLMID: r.LLMID, Model: models.BoundTraceIdentity(r.Name), Currency: currencyOf(r)}
			addInput(&u.LedgerAmounts, b, c, split[i], costs[i])
			found.add(b.Name, server, u)
		}
	}
	return found.sorted(l.called)
}

// mcpServers are the MCP servers whose tools are defined in the calls of a
// rollup, by name. known is false when which of them were called cannot be told,
// as the rollup had too many tools to name them all.
func mcpServers(usage []models.LedgerUsage) (servers []mcpTool, known bool) {
	found, called := mcpTools{}, calledIn(usage)
	for _, u := range usage {
		if u.CategoryID == contextledger.CategoryMCPToolDefs && u.Tool != models.LedgerOtherTools && !vendorRun[u.Tool] {
			found.add(u.Tool, u.Tool, u)
		}
	}
	return found.sorted(called), !called[models.LedgerOtherTools]
}

// calledIn are the tools and MCP servers of a rollup that have more than
// definitions.
func calledIn(usage []models.LedgerUsage) map[string]bool {
	out := map[string]bool{}
	for _, u := range usage {
		if u.CategoryID != contextledger.CategoryMCPToolDefs && u.CategoryID != contextledger.CategoryToolDefs {
			out[u.Tool] = true
		}
	}
	return out
}

type mcpTools map[string]*mcpTool

// add adds what definitions took.
func (t mcpTools) add(name, server string, u models.LedgerUsage) {
	tool := t[name]
	if tool == nil {
		tool = &mcpTool{Name: name, Server: server}
		t[name] = tool
	}
	i := slices.IndexFunc(tool.Defs, func(d models.LedgerUsage) bool {
		return d.LLMID == u.LLMID && d.Model == u.Model && d.Currency == u.Currency
	})
	if i < 0 {
		tool.Defs = append(tool.Defs, u)
		return
	}
	addAmounts(&tool.Defs[i].LedgerAmounts, u.LedgerAmounts)
}

func (t mcpTools) sorted(called map[string]bool) []mcpTool {
	var out []mcpTool
	for _, tool := range slices.SortedFunc(maps.Values(t), func(a, b *mcpTool) int { return cmp.Compare(a.Name, b.Name) }) {
		tool.Called = called[tool.Name]
		out = append(out, *tool)
	}
	return out
}
