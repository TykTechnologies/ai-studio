//go:build enterprise
// +build enterprise

package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// @Summary Create a new group
// @Description Create a new group with the provided information
// @Tags groups
// @Accept json
// @Produce json
// @Param group body GroupInput true "Group information"
// @Success 201 {object} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups [post]
// @Security BearerAuth
func (a *API) createGroup(c *gin.Context) {
	var input GroupInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("malformed request body: "+err.Error()))
		return
	}
	// Catalogue references by external_id are PUT by-external-id's (p8a.80).
	if !refuseApplyOnlyRefs(c, "groups", "catalogue_external_ids", "data_catalogue_external_ids", "tool_catalogue_external_ids") {
		return
	}
	// Optional data.attributes.external_id and managed_by.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindGroup, "", err)
		return
	}

	// Linked catalogues must be visible to the caller (404 otherwise).
	for _, link := range []struct {
		kind catalogueKind
		ids  *[]uint
	}{
		{llmCatalogueKind, &input.Data.Attributes.Catalogues},
		{dataCatalogueKind, &input.Data.Attributes.DataCatalogues},
		{toolCatalogueKind, &input.Data.Attributes.ToolCatalogues},
	} {
		ids, ok := a.mergeTeamCatalogueLinks(c, link.kind, *link.ids, nil)
		if !ok {
			return
		}
		*link.ids = ids
	}
	// Every linked catalogue exists before anything is written (422).
	if !a.requireGroupLinksLive(c, input.Data.Attributes.Catalogues, input.Data.Attributes.DataCatalogues, input.Data.Attributes.ToolCatalogues) {
		return
	}

	owners, _, ok := bindGroupOwners(c)
	if !ok || !ownersAreMembers(c, owners, input.Data.Attributes.Members) {
		return
	}

	group, err := a.service.CreateGroupWithRef(
		ref,
		input.Data.Attributes.Name,
		input.Data.Attributes.Members,
		input.Data.Attributes.Catalogues,
		input.Data.Attributes.DataCatalogues,
		input.Data.Attributes.ToolCatalogues,
	)
	if err != nil {
		a.writeGroupError(c, ref, err)
		return
	}
	if len(owners) > 0 {
		if err := a.service.SetGroupOwners(group.ID, owners); err != nil {
			a.writeGroupOwnersError(c, err)
			return
		}
	}

	c.JSON(http.StatusCreated, gin.H{"data": a.finishGroup(c, a.serializeTeam(c, group))})
}

// @Summary Get a group by ID
// @Description Get details of a group by its ID
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Success 200 {object} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /groups/{id} [get]
// @Security BearerAuth
func (a *API) getGroup(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	group, err := a.service.GetGroupByID(uint(id), "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Group not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishGroup(c, a.serializeTeam(c, group))})
}

// @Summary Update a group
// @Description Update an existing group's information
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param group body GroupInput true "Updated group information"
// @Success 200 {object} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id} [patch]
// @Security BearerAuth
func (a *API) updateGroup(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("invalid group ID"))
		return
	}

	var input GroupInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("malformed request body: "+err.Error()))
		return
	}
	// Catalogue references by external_id are PUT by-external-id's (p8a.80).
	if !refuseApplyOnlyRefs(c, "groups", "catalogue_external_ids", "data_catalogue_external_ids", "tool_catalogue_external_ids") {
		return
	}
	// An omitted member or catalogue list keeps the stored one: a rename
	// must not revoke the group's access.
	present, err := boundAttributeKeys(c)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	stored, err := a.service.GetGroupByID(uint(id), "Users", "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}
	// data.attributes.external_id can be set once, while the group has
	// none (adoption, the Default group included); omitted, the stored one
	// is kept.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindGroup, "", err)
		return
	}
	base := input.Data.Attributes
	base.Name = stored.Name
	base.Members, base.Catalogues, base.DataCatalogues, base.ToolCatalogues = stored.ExtractAssociationsIDs()
	if err := patchOnto(&input.Data.Attributes, base, present); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	// New members get the team's roles: no more than the caller holds
	// (E-H2), as on PUT /groups/:id/users.
	if len(newIDs(base.Members, input.Data.Attributes.Members)) > 0 && !a.mayJoinGroups(c, []uint{uint(id)}) {
		return
	}
	// Members who leave may lose full administrator (E-H1).
	if !a.mayLeaveGroup(c, uint(id), newIDs(input.Data.Attributes.Members, base.Members)) {
		return
	}
	// The lists the body sends (checked live below).
	var submitted groupLinks
	if _, ok := present["catalogues"]; ok {
		submitted.Catalogues = append([]uint{}, input.Data.Attributes.Catalogues...)
	}
	if _, ok := present["data_catalogues"]; ok {
		submitted.DataCatalogues = append([]uint{}, input.Data.Attributes.DataCatalogues...)
	}
	if _, ok := present["tool_catalogues"]; ok {
		submitted.ToolCatalogues = append([]uint{}, input.Data.Attributes.ToolCatalogues...)
	}
	// A submitted catalogue list replaces the visible links only: links to
	// catalogues the caller cannot see are kept.
	for _, link := range []struct {
		key    string
		kind   catalogueKind
		ids    *[]uint
		stored []uint
	}{
		{"catalogues", llmCatalogueKind, &input.Data.Attributes.Catalogues, base.Catalogues},
		{"data_catalogues", dataCatalogueKind, &input.Data.Attributes.DataCatalogues, base.DataCatalogues},
		{"tool_catalogues", toolCatalogueKind, &input.Data.Attributes.ToolCatalogues, base.ToolCatalogues},
	} {
		if _, ok := present[link.key]; !ok {
			continue
		}
		ids, ok := a.mergeTeamCatalogueLinks(c, link.kind, *link.ids, link.stored)
		if !ok {
			return
		}
		*link.ids = ids
	}
	// Every catalogue the body links exists before anything is written
	// (422); the kept stored links are not checked again.
	if !a.requireGroupLinksLive(c, submitted.Catalogues, submitted.DataCatalogues, submitted.ToolCatalogues) {
		return
	}

	// Owners must be members once the update is done; owners removed from
	// the members lose their ownership.
	owners, ownersSent, ok := bindGroupOwners(c)
	if !ok || ownersSent && !ownersAreMembers(c, owners, input.Data.Attributes.Members) {
		return
	}

	group, err := a.service.UpdateGroupWithRef(
		uint(id),
		ref,
		input.Data.Attributes.Name,
		input.Data.Attributes.Members,
		input.Data.Attributes.Catalogues,
		input.Data.Attributes.DataCatalogues,
		input.Data.Attributes.ToolCatalogues,
	)
	if err != nil {
		a.writeGroupError(c, ref, err)
		return
	}
	if ownersSent {
		if err := a.service.SetGroupOwners(group.ID, owners); err != nil {
			a.writeGroupOwnersError(c, err)
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": a.finishGroup(c, a.serializeTeam(c, group))})
}

// @Summary Delete a group
// @Description Delete a group by its ID
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id} [delete]
// @Security BearerAuth
func (a *API) deleteGroup(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	// Prevent deletion of Default group
	group, err := a.service.GetGroupByID(uint(id))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			helpers.SendErrorResponse(c, helpers.NewNotFoundError("Group not found"))
			return
		}
		helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
		return
	}

	if group.IsDefault() {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Cannot delete the Default group"))
		return
	}
	// Deleting the team takes every member out of it (E-H1).
	members, err := a.groupMemberIDs(c, uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Failed to read group members: "+err.Error()))
		return
	}
	if !a.mayLeaveGroup(c, uint(id), members) {
		return
	}

	err = a.service.DeleteGroup(uint(id))
	if errors.Is(err, services.ErrGroupHasPolicy) || errors.Is(err, services.ErrGroupInRollout) {
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List all groups
// @Description Get a list of all groups
// @Tags groups
// @Accept json
// @Produce json
// @Param external_id query string false "Only the object with this caller-defined external_id (declarative management)"
// @Success 200 {array} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups [get]
// @Security BearerAuth
func (a *API) listGroups(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	searchTerm := c.Query("search")
	sort := c.Query("sort")
	if sort == "" {
		sort = "id"
	}

	var scopes []func(*gorm.DB) *gorm.DB
	extFilter, ok := externalIDListFilterOn(c, "groups.external_id")
	if !ok {
		return
	}
	if extFilter != nil {
		scopes = append(scopes, extFilter)
	}

	groups, memberCounts, totalCount, totalPages, err := a.service.GetGroupsWithMemberCounts(searchTerm, pageSize, pageNumber, all, sort, scopes...)
	if errors.Is(err, models.ErrInvalidSort) {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	// Catalogues the caller cannot see are left out, names and counts (B4f).
	for i := range groups {
		a.hideTeamCatalogues(c, &groups[i])
	}
	c.JSON(http.StatusOK, gin.H{"data": a.finishGroupList(c, serializeGroupsForList(groups, memberCounts))})
}

// @Summary Add a user to a group
// @Description Add a user to a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param user body UserGroupInput true "User to add"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/users [post]
// @Security BearerAuth
func (a *API) addUserToGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	var input UserGroupInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	userID, err := strconv.ParseUint(input.Data.ID, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid user ID"}},
		})
		return
	}

	// Joining a team gives its roles: no more than the caller holds (E-H2).
	if !a.mayJoinGroups(c, []uint{uint(groupID)}) {
		return
	}

	err = a.service.AddUserToGroup(uint(userID), uint(groupID))
	if ee, exceeded := entitlements.AsExceeded(err); exceeded {
		helpers.SendErrorResponse(c, ee.HTTPError())
		return
	}
	var he helpers.ErrorResponse
	if errors.As(err, &he) {
		helpers.SendErrorResponse(c, he)
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Remove a user from a group
// @Description Remove a user from a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param userId path int true "User ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/users/{userId} [delete]
// @Security BearerAuth
func (a *API) removeUserFromGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	userID, err := strconv.ParseUint(c.Param("userId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid user ID"}},
		})
		return
	}

	// Leaving a team that makes them a full administrator demotes them (E-H1).
	if !a.mayLeaveGroup(c, uint(groupID), []uint{uint(userID)}) {
		return
	}

	err = a.service.RemoveUserFromGroup(uint(userID), uint(groupID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List users in a group
// @Description Get a list of all users in a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Success 200 {array} UserResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/users [get]
// @Security BearerAuth
func (a *API) listGroupUsers(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	pageSize, pageNumber, all := getPaginationParams(c)

	users, totalCount, totalPages, err := a.service.GetGroupUsers(uint(groupID), pageSize, pageNumber, all)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, gin.H{"data": a.finishUsers(c, serializeUsers(users))})
}

// @Summary Update group users
// @Description Update the users in a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param users body GroupUsersInput true "Users to update"
// @Success 200 {object} object
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/users [put]
// @Security BearerAuth
func (a *API) updateGroupUsers(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid group ID"))
		return
	}

	var input GroupUsersInput
	if err := c.ShouldBindJSON(&input); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Malformed request body"))
		return
	}

	// New members get the team's roles: no more than the caller holds
	// (E-H2). Removing members grants nothing.
	current, err := a.groupMemberIDs(c, uint(id))
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Failed to read group members: "+err.Error()))
		return
	}
	if len(newIDs(current, input.Data.Attributes.Members)) > 0 && !a.mayJoinGroups(c, []uint{uint(id)}) {
		return
	}
	// Members who leave may lose full administrator (E-H1).
	if !a.mayLeaveGroup(c, uint(id), newIDs(input.Data.Attributes.Members, current)) {
		return
	}

	err = a.service.UpdateGroupUsers(uint(id), input.Data.Attributes.Members)
	if ee, exceeded := entitlements.AsExceeded(err); exceeded {
		helpers.SendErrorResponse(c, ee.HTTPError())
		return
	}
	var he helpers.ErrorResponse
	if errors.As(err, &he) {
		helpers.SendErrorResponse(c, he)
		return
	}
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Failed to update group users: "+err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "success"})
}

func serializeGroupForList(group *models.Group, memberCounts []models.GroupMemberCount) GroupListResponse {
	response := GroupListResponse{
		Type: "groups",
		ID:   strconv.FormatUint(uint64(group.ID), 10),
	}

	response.Attributes.Name = group.Name
	response.Attributes.ExternalRefAttributes = externalRefAttributes(group.ExternalRef, group.UpdatedAt)
	response.Attributes.UserCount = group.GetMembersCount(memberCounts)
	response.Attributes.CatalogueCount = group.GetCataloguesCount()
	response.Attributes.DataCatalogueCount = group.GetDataCataloguesCount()
	response.Attributes.ToolCatalogueCount = group.GetToolCataloguesCount()

	catalogueNames := make([]string, len(group.Catalogues))
	for i, cat := range group.Catalogues {
		catalogueNames[i] = cat.Name
	}

	response.Attributes.CatalogueNames = catalogueNames

	dataCatalogueNames := make([]string, len(group.DataCatalogues))
	for i, cat := range group.DataCatalogues {
		dataCatalogueNames[i] = cat.Name
	}

	response.Attributes.DataCatalogueNames = dataCatalogueNames

	toolCatalogueNames := make([]string, len(group.ToolCatalogues))
	for i, cat := range group.ToolCatalogues {
		toolCatalogueNames[i] = cat.Name
	}

	response.Attributes.ToolCatalogueNames = toolCatalogueNames

	return response
}

func serializeGroupsForList(groups models.Groups, memberCounts []models.GroupMemberCount) []GroupListResponse {
	result := make([]GroupListResponse, len(groups))
	for i, group := range groups {
		result[i] = serializeGroupForList(&group, memberCounts)
	}

	return result
}

func serializeGroup(group *models.Group) GroupResponse {
	response := GroupResponse{
		Type: "groups",
		ID:   strconv.FormatUint(uint64(group.ID), 10),
		Attributes: GroupAttributes{
			Name: group.Name,

			ExternalRefAttributes: externalRefAttributes(group.ExternalRef, group.UpdatedAt),
		},
	}

	if len(group.Users) > 0 {
		response.Attributes.Users = serializeUsers(group.Users)
	}

	if len(group.Catalogues) > 0 {
		response.Attributes.Catalogues = serializeCatalogues(group.Catalogues)
	}

	if len(group.DataCatalogues) > 0 {
		response.Attributes.DataCatalogues = serializeDataCatalogues(group.DataCatalogues)
	}

	if len(group.ToolCatalogues) > 0 {
		response.Attributes.ToolCatalogues = serializeToolCatalogues(group.ToolCatalogues, nil)
	}

	return response
}

// serializeGroups is now in common_serializers.go (available in both CE and ENT)

// Add these new handler functions to the existing file

// @Summary Add a catalogue to a group
// @Description Add a catalogue to a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param catalogue body GroupCatalogueInput true "Catalogue to add"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/catalogues [post]
// @Security BearerAuth
func (a *API) addCatalogueToGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	var input GroupCatalogueInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	catalogueID, err := strconv.ParseUint(input.Data.ID, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid catalogue ID"}},
		})
		return
	}

	if !a.requireCatalogueVisible(c, llmCatalogueKind, uint(catalogueID)) {
		return
	}
	err = a.service.AddCatalogueToGroup(uint(catalogueID), uint(groupID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Remove a catalogue from a group
// @Description Remove a catalogue from a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param catalogueId path int true "Catalogue ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/catalogues/{catalogueId} [delete]
// @Security BearerAuth
func (a *API) removeCatalogueFromGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	catalogueID, err := strconv.ParseUint(c.Param("catalogueId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid catalogue ID"}},
		})
		return
	}

	if !a.requireCatalogueVisible(c, llmCatalogueKind, uint(catalogueID)) {
		return
	}
	err = a.service.RemoveCatalogueFromGroup(uint(catalogueID), uint(groupID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List catalogues in a group
// @Description Get a list of all catalogues in a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Success 200 {array} CatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/catalogues [get]
// @Security BearerAuth
func (a *API) listGroupCatalogues(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	// Hidden catalogues are left out in the query.
	catalogues, err := a.service.GetGroupCatalogues(uint(groupID), a.workspaceListScope(c, "catalogues", "catalogues.workspace_id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeCatalogues(catalogues)})
}

// Add this function to group_handlers.go

// @Summary Get groups for a user
// @Description Get a list of all groups a specific user belongs to
// @Tags groups
// @Accept json
// @Produce json
// @Param userId path int true "User ID"
// @Success 200 {array} GroupResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /users/{userId}/groups [get]
// @Security BearerAuth
func (a *API) getUserGroups(c *gin.Context) {
	userID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid user ID"}},
		})
		return
	}

	groups, err := a.service.GetGroupsByUserID(uint(userID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeGroups(groups)})
}

// @Summary Add a data catalogue to a group
// @Description Add a data catalogue to a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param dataCatalogue body DataCatalogueInput true "Data Catalogue to add"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/data-catalogues [post]
// @Security BearerAuth
func (a *API) addDataCatalogueToGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	var input GroupDataCatalogueInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	dataCatalogueID, err := strconv.ParseUint(input.Data.ID, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	if !a.requireCatalogueVisible(c, dataCatalogueKind, uint(dataCatalogueID)) {
		return
	}
	err = a.service.AddDataCatalogueToGroup(uint(dataCatalogueID), uint(groupID))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Data catalogue or group not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Remove a data catalogue from a group
// @Description Remove a data catalogue from a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param dataCatalogueId path int true "Data Catalogue ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/data-catalogues/{dataCatalogueId} [delete]
// @Security BearerAuth
func (a *API) removeDataCatalogueFromGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	dataCatalogueID, err := strconv.ParseUint(c.Param("dataCatalogueId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}},
		})
		return
	}

	if !a.requireCatalogueVisible(c, dataCatalogueKind, uint(dataCatalogueID)) {
		return
	}
	err = a.service.RemoveDataCatalogueFromGroup(uint(dataCatalogueID), uint(groupID))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Data catalogue or group not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List data catalogues in a group
// @Description Get a list of all data catalogues in a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Success 200 {array} DataCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/data-catalogues [get]
// @Security BearerAuth
func (a *API) listGroupDataCatalogues(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	// Hidden data catalogues are left out in the query.
	dataCatalogues, err := a.service.GetGroupDataCatalogues(uint(groupID), a.workspaceListScope(c, "data-catalogues", "data_catalogues.workspace_id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeDataCatalogues(dataCatalogues)})
}

// @Summary Add a tool catalogue to a group
// @Description Add a tool catalogue to a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param toolCatalogue body GroupToolCatalogueInput true "Tool Catalogue to add"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/tool-catalogues [post]
// @Security BearerAuth
func (a *API) addToolCatalogueToGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	var input GroupToolCatalogueInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	toolCatalogueID, err := strconv.ParseUint(input.Data.ID, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool catalogue ID"}},
		})
		return
	}

	if !a.requireCatalogueVisible(c, toolCatalogueKind, uint(toolCatalogueID)) {
		return
	}
	err = a.service.AddToolCatalogueToGroup(uint(toolCatalogueID), uint(groupID))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Tool catalogue or group not found"}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Remove a tool catalogue from a group
// @Description Remove a tool catalogue from a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param toolCatalogueId path int true "Tool Catalogue ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/tool-catalogues/{toolCatalogueId} [delete]
// @Security BearerAuth
func (a *API) removeToolCatalogueFromGroup(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	toolCatalogueID, err := strconv.ParseUint(c.Param("toolCatalogueId"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool catalogue ID"}},
		})
		return
	}

	if !a.requireCatalogueVisible(c, toolCatalogueKind, uint(toolCatalogueID)) {
		return
	}
	err = a.service.RemoveToolCatalogueFromGroup(uint(toolCatalogueID), uint(groupID))
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Tool catalogue or group not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary List tool catalogues in a group
// @Description Get a list of all tool catalogues in a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Success 200 {array} ToolCatalogueResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/tool-catalogues [get]
// @Security BearerAuth
func (a *API) listGroupToolCatalogues(c *gin.Context) {
	groupID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid group ID"}},
		})
		return
	}

	pageSize, pageNumber, all := getPaginationParams(c)

	// Hidden catalogues are left out before the count, so totals match.
	toolCatalogues, totalCount, totalPages, err := a.service.GetGroupToolCatalogues(uint(groupID), pageSize, pageNumber, all,
		a.workspaceListScope(c, "tool-catalogues", "tool_catalogues.workspace_id"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, gin.H{"data": serializeToolCatalogues(toolCatalogues, a.config.DB)})
}

// @Summary Update group catalogues
// @Description Update the catalogues in a specific group
// @Tags groups
// @Accept json
// @Produce json
// @Param id path int true "Group ID"
// @Param catalogues body GroupCataloguesRequest true "Catalogues to update"
// @Success 200 {object} object
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /groups/{id}/catalogues [put]
// @Security BearerAuth
func (a *API) updateGroupCatalogues(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid group ID"))
		return
	}

	var req GroupCataloguesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Malformed request body"))
		return
	}

	stored, err := a.service.GetGroupByID(uint(id), "Catalogues", "DataCatalogues", "ToolCatalogues")
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}
	_, storedCats, storedData, storedTools := stored.ExtractAssociationsIDs()
	submitted := groupLinks{
		append([]uint{}, req.Data.Attributes.Catalogues...),
		append([]uint{}, req.Data.Attributes.DataCatalogues...),
		append([]uint{}, req.Data.Attributes.ToolCatalogues...),
	}
	for _, link := range []struct {
		kind   catalogueKind
		ids    *[]uint
		stored []uint
	}{
		{llmCatalogueKind, &req.Data.Attributes.Catalogues, storedCats},
		{dataCatalogueKind, &req.Data.Attributes.DataCatalogues, storedData},
		{toolCatalogueKind, &req.Data.Attributes.ToolCatalogues, storedTools},
	} {
		ids, ok := a.mergeTeamCatalogueLinks(c, link.kind, *link.ids, link.stored)
		if !ok {
			return
		}
		*link.ids = ids
	}
	// Every catalogue the body links exists before anything is written
	// (422); the kept stored links are not checked again.
	if !a.requireGroupLinksLive(c, submitted.Catalogues, submitted.DataCatalogues, submitted.ToolCatalogues) {
		return
	}

	err = a.service.UpdateGroupCatalogues(
		uint(id),
		req.Data.Attributes.Catalogues,
		req.Data.Attributes.DataCatalogues,
		req.Data.Attributes.ToolCatalogues,
	)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Failed to update group catalogues: "+err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "success"})
}

// serializeToolCatalogues is now in common_serializers.go (available in both CE and ENT)

// Helper function to serialize a single ToolCatalogue
func serializeToolCatalogue(tc *models.ToolCatalogue, db *gorm.DB) ToolCatalogueResponse {
	return ToolCatalogueResponse{
		Type: "tool-catalogues",
		ID:   strconv.FormatUint(uint64(tc.ID), 10),
		Attributes: struct {
			Name             string         `json:"name"`
			ShortDescription string         `json:"short_description"`
			LongDescription  string         `json:"long_description"`
			Icon             string         `json:"icon"`
			Tools            []ToolResponse `json:"tools"`
			Tags             []TagResponse  `json:"tags"`
			WorkspaceID      uint           `json:"workspace_id,omitempty"`

			ExternalRefAttributes
		}{
			Name:             tc.Name,
			ShortDescription: tc.ShortDescription,
			LongDescription:  tc.LongDescription,
			Icon:             tc.Icon,
			Tools:            serializeToolsSlim(tc.Tools, db),
			Tags:             serializeTags(tc.Tags),

			ExternalRefAttributes: externalRefAttributes(tc.ExternalRef, tc.UpdatedAt),
		},
	}
}

// serializeTeam serializes a team for the admin API, leaving out the
// catalogues the caller cannot see (B4f).
func (a *API) serializeTeam(c *gin.Context, group *models.Group) GroupResponse {
	a.hideTeamCatalogues(c, group)
	return serializeGroup(group)
}

// bindGroupOwners reads data.attributes.owner_ids, the members who own the
// team: they receive its spend anomaly notifications and see its anomalies.
// sent is false when the body has no owner_ids (an update keeps the stored
// owners).
func bindGroupOwners(c *gin.Context) (owners []uint, sent bool, ok bool) {
	var body struct {
		Data struct {
			Attributes struct {
				OwnerIDs *[]uint `json:"owner_ids"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := c.ShouldBindBodyWith(&body, binding.JSON); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("malformed request body: "+err.Error()))
		return nil, false, false
	}
	if body.Data.Attributes.OwnerIDs == nil {
		return nil, false, true
	}
	return *body.Data.Attributes.OwnerIDs, true, true
}

// ownersAreMembers answers 400 unless every owner is in members.
func ownersAreMembers(c *gin.Context, owners, members []uint) bool {
	for _, id := range owners {
		if !slices.Contains(members, id) {
			helpers.SendErrorResponse(c, helpers.NewBadRequestError(fmt.Sprintf("%v: user %d", models.ErrGroupOwnerNotMember, id)))
			return false
		}
	}
	return true
}

// writeGroupOwnersError answers a failure to set a team's owners.
func (a *API) writeGroupOwnersError(c *gin.Context, err error) {
	if errors.Is(err, models.ErrGroupOwnerNotMember) {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}
	helpers.SendErrorResponse(c, err)
}
