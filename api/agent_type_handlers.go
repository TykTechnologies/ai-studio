package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// Admin API of the agent type catalog (TAS-83). Both editions have it.

// AgentTypeInput creates or changes an agent type. In an update, a field left
// out keeps its value.
type AgentTypeInput struct {
	Name *string `json:"name"`
	// Detection holds user_agent_pattern: the product name at the start of
	// the User-Agent, or its beginning followed by "*". Only hub-managed
	// Microgateways use it.
	Detection *models.AgentTypeDetection `json:"detection"`
	// MinVersion and BlockedVersions flag requests of other versions; they
	// block nothing.
	MinVersion      *string   `json:"min_version"`
	BlockedVersions *[]string `json:"blocked_versions"`
}

// AgentTypeCreateInput creates a custom agent type. The id is fixed
// afterwards.
type AgentTypeCreateInput struct {
	ID string `json:"id"`
	AgentTypeInput
}

// AgentTypeListMeta says how full the list of discovered types is.
type AgentTypeListMeta struct {
	Discovered      int `json:"discovered"`
	DiscoveredLimit int `json:"discovered_limit"`
	// DiscoveredFull is set when the list is at its limit; a new type is only
	// added if an old unused one can make room. Delete discovered types, or
	// make them custom ones, to make room.
	DiscoveredFull bool `json:"discovered_full"`
}

// AgentTypeListResponse is the catalog.
type AgentTypeListResponse struct {
	Data []models.CatalogAgentType `json:"data"`
	Meta AgentTypeListMeta         `json:"meta"`
}

func (in AgentTypeInput) service() services.AgentTypeInput {
	out := services.AgentTypeInput{Name: in.Name, MinVersion: in.MinVersion, BlockedVersions: in.BlockedVersions}
	if in.Detection != nil {
		out.UserAgentPattern = &in.Detection.UserAgentPattern
	}
	return out
}

func (a *API) agentTypes() *services.AgentTypeService {
	var events *services.SystemEventEmitter
	if a.service != nil {
		events = a.service.SystemEvents
	}
	return services.NewAgentTypeService(a.config.DB, events)
}

func respondAgentTypeError(c *gin.Context, err error) {
	var input *services.AgentTypeInputError
	switch {
	case errors.Is(err, services.ErrAgentTypeNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", err.Error())
	case errors.Is(err, services.ErrAgentTypeExists), errors.Is(err, services.ErrAgentTypeBuiltin),
		errors.Is(err, services.ErrAgentTypeAssigned), errors.Is(err, services.ErrAgentTypeLimit):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.As(err, &input):
		jsonError(c, http.StatusBadRequest, "Bad Request", input.Msg)
	default:
		slog.Error("agent type request failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the agent type")
	}
}

// @Summary List agent types
// @Description The catalog of coding agents: built-in, custom, and discovered in traffic. request_count is approximate; usage reports have the exact numbers. last_seen_version is the version the latest call gave, not the highest one, as the client reports it. meta.discovered_full says that the list of discovered types is at its limit; a new type is only added if an old unused one can make room.
// @Tags agent-types
// @Produce json
// @Success 200 {object} AgentTypeListResponse
// @Router /agent-types [get]
// @Security BearerAuth
func (a *API) listAgentTypes(c *gin.Context) {
	list, err := a.agentTypes().List()
	if err != nil {
		respondAgentTypeError(c, err)
		return
	}
	c.JSON(http.StatusOK, AgentTypeListResponse{Data: list.Types, Meta: AgentTypeListMeta{
		Discovered: list.Discovered, DiscoveredLimit: list.DiscoveredLimit, DiscoveredFull: list.Discovered >= list.DiscoveredLimit,
	}})
}

// @Summary Get an agent type
// @Description request_count is approximate. last_seen_version is the version the latest call gave, not the highest one, as the client reports it.
// @Tags agent-types
// @Produce json
// @Param id path string true "Agent type ID"
// @Success 200 {object} map[string]models.CatalogAgentType
// @Failure 404 {object} ErrorResponse
// @Router /agent-types/{id} [get]
// @Security BearerAuth
func (a *API) getAgentType(c *gin.Context) {
	t, err := a.agentTypes().Get(c.Param("id"))
	if err != nil {
		respondAgentTypeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

// @Summary Create a custom agent type
// @Description The id of a discovered type makes that a custom one. detection.user_agent_pattern is the product name at the start of the User-Agent, or its beginning followed by "*"; it is used on hub-managed Microgateways only, not by the gateway embedded in AI Studio. Without a pattern, a type is known only from clients that declare it and from verified agents. A client that declares its type with "-" or "." (X-Tyk-Agent-Type) belongs to the id with "_" instead; usage records keep the id as it was sent. min_version and blocked_versions flag requests and block nothing. At most 100 custom types.
// @Tags agent-types
// @Accept json
// @Produce json
// @Param input body AgentTypeCreateInput true "Agent type"
// @Success 201 {object} map[string]models.CatalogAgentType
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /agent-types [post]
// @Security BearerAuth
func (a *API) createAgentType(c *gin.Context) {
	var in AgentTypeCreateInput
	if !bindPolicyInput(c, &in) {
		return
	}
	t, err := a.agentTypes().Create(in.ID, in.service(), currentUserID(c))
	if err != nil {
		respondAgentTypeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": t})
}

// @Summary Update an agent type
// @Description A field left out keeps its value. A built-in type keeps its name, and with detection_fixed it has no pattern to set, as the gateway recognises it itself; a discovered type becomes a custom one. detection.user_agent_pattern is used on hub-managed Microgateways only. min_version and blocked_versions flag requests and block nothing.
// @Tags agent-types
// @Accept json
// @Produce json
// @Param id path string true "Agent type ID"
// @Param input body AgentTypeInput true "Changes"
// @Success 200 {object} map[string]models.CatalogAgentType
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /agent-types/{id} [put]
// @Security BearerAuth
func (a *API) updateAgentType(c *gin.Context) {
	var in AgentTypeInput
	if !bindPolicyInput(c, &in) {
		return
	}
	t, err := a.agentTypes().Update(c.Param("id"), in.service(), currentUserID(c))
	if err != nil {
		respondAgentTypeError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": t})
}

// @Summary Delete an agent type
// @Description A custom or discovered one. If it is still used, it comes back as a discovered type. Refused for a built-in type and while a policy pack is assigned to it. Usage records keep the id.
// @Tags agent-types
// @Param id path string true "Agent type ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /agent-types/{id} [delete]
// @Security BearerAuth
func (a *API) deleteAgentType(c *gin.Context) {
	if err := a.agentTypes().Delete(c.Param("id"), currentUserID(c)); err != nil {
		respondAgentTypeError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
