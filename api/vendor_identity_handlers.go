package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
	"github.com/gin-gonic/gin"
)

// Which Studio user a vendor's user is, for vendors that report user names and
// not email addresses (Enterprise, TAS-112).

const (
	maxIdentityBody     = 64 << 10
	maxIdentityImport   = 4 << 20
	maxIdentityPageSize = 200
)

// VendorIdentity is a user of a vendor.
type VendorIdentity struct {
	// ID is the vendor's own id of the user, which stays when the name changes.
	ID string `json:"id"`
	// Name is the user name, "" if no use of the user is stored.
	Name string `json:"name"`
	// LastDay is the last UTC day with use, as 2026-12-31, null for none.
	LastDay *string `json:"last_day"`
	// User is the Studio user, null if none is set.
	User *VendorIdentityUser `json:"user"`
}

// VendorIdentityUser is the Studio user of a vendor's user.
type VendorIdentityUser struct {
	ID    uint   `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// VendorIdentitiesResponse is a page of a vendor's users.
type VendorIdentitiesResponse struct {
	Data []VendorIdentity `json:"data"`
	// Total is how many users the filters leave, and Unmapped how many of all
	// have no Studio user.
	Total    int `json:"total"`
	Unmapped int `json:"unmapped"`
}

// VendorIdentityInput is the body of PUT /vendor-identities/{vendor}/{id}.
type VendorIdentityInput struct {
	// Email is the address of the Studio user.
	Email string `json:"email" binding:"required"`
}

// VendorIdentityImportInput is the body of POST /vendor-identities/{vendor}/import.
type VendorIdentityImportInput struct {
	// CSV has a first line with the names of the columns, of which username and
	// email are read.
	CSV string `json:"csv" binding:"required"`
}

// VendorIdentityImportResponse says what an import did.
type VendorIdentityImportResponse struct {
	Mapped    int `json:"mapped"`
	Unchanged int `json:"unchanged"`
	// Refused are the lines that were left out.
	Refused []vendorusage.RefusedLine `json:"refused"`
}

func vendorIdentityError(c *gin.Context, err error) {
	if errors.Is(err, vendorusage.ErrNoAccount) {
		jsonError(c, http.StatusNotFound, "Not Found", vendorusage.ErrNoAccount.Error())
		return
	}
	vendorConnectorError(c, err)
}

// identityBody reads a body of at most limit bytes, or answers and returns false.
func identityBody(c *gin.Context, limit int64, in any, what string) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	err := c.ShouldBindJSON(in)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		jsonError(c, http.StatusRequestEntityTooLarge, "Request Entity Too Large", "the request is too large")
	case err != nil:
		jsonError(c, http.StatusBadRequest, "Bad Request", what)
	}
	return err == nil
}

// @Summary List the users of a vendor that reports user names
// @Description Those with imported use or a mapping, with the Studio user that each is mapped to (Enterprise).
// @Tags vendor-usage
// @Produce json
// @Param vendor path string true "Vendor, one with no_email in the list of connectors"
// @Param search query string false "Part of the user name, or of the Studio user's name or email address"
// @Param unmapped query bool false "Only users without a Studio user"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "Users per page, at most 200"
// @Success 200 {object} VendorIdentitiesResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /vendor-identities/{vendor} [get]
// @Security BearerAuth
func (a *API) listVendorIdentities(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	size, page, _ := getPaginationParams(c)
	if c.IsAborted() {
		return
	}
	size = min(size, maxIdentityPageSize)
	accounts, err := vendorusage.Accounts(a.service.DB.WithContext(c.Request.Context()), c.Param("vendor"))
	if err != nil {
		vendorIdentityError(c, err)
		return
	}
	out := VendorIdentitiesResponse{Data: []VendorIdentity{}}
	search, onlyUnmapped := strings.ToLower(strings.TrimSpace(c.Query("search"))), c.Query("unmapped") == "true"
	accounts = slices.DeleteFunc(accounts, func(v vendorusage.VendorAccount) bool {
		texts := []string{v.Name}
		if v.User == nil {
			out.Unmapped++
		} else {
			texts = append(texts, v.User.Name, v.User.Email)
		}
		return onlyUnmapped && v.User != nil || !slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(strings.ToLower(t), search) })
	})
	out.Total = len(accounts)
	first := out.Total
	if page-1 <= out.Total/size { // else the product can overflow
		first = min(first, (page-1)*size)
	}
	for _, v := range accounts[first:min(out.Total, first+size)] {
		row := VendorIdentity{ID: v.ID, Name: v.Name}
		if v.LastDay != "" {
			row.LastDay = &v.LastDay
		}
		if v.User != nil {
			row.User = &VendorIdentityUser{ID: v.User.ID, Name: v.User.Name, Email: v.User.Email}
		}
		out.Data = append(out.Data, row)
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Say which Studio user a vendor's user is
// @Description Counts for all days, also those imported before. It ends when the Studio user is deleted (Enterprise).
// @Tags vendor-usage
// @Accept json
// @Param vendor path string true "Vendor"
// @Param id path string true "The vendor's id of the user"
// @Param user body VendorIdentityInput true "Studio user"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-identities/{vendor}/{id} [put]
// @Security BearerAuth
func (a *API) setVendorIdentity(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	var in VendorIdentityInput
	if !identityBody(c, maxIdentityBody, &in, "email is required") {
		return
	}
	before, after, err := vendorusage.MapAccount(a.service.DB.WithContext(c.Request.Context()), c.Param("vendor"), c.Param("id"), in.Email)
	if err != nil {
		vendorIdentityError(c, err)
		return
	}
	change := audit.Change{ID: strconv.FormatUint(uint64(after.ID), 10), New: after}
	if before != nil {
		change.Old = before
	}
	if before == nil || before.UserID != after.UserID {
		audit.ReportChange(c, change)
	}
	c.Status(http.StatusNoContent)
}

// @Summary Remove the Studio user of a vendor's user
// @Tags vendor-usage
// @Param vendor path string true "Vendor"
// @Param id path string true "The vendor's id of the user"
// @Success 204
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-identities/{vendor}/{id} [delete]
// @Security BearerAuth
func (a *API) deleteVendorIdentity(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	before, err := vendorusage.UnmapAccount(a.service.DB.WithContext(c.Request.Context()), c.Param("vendor"), c.Param("id"))
	if err != nil {
		vendorIdentityError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: strconv.FormatUint(uint64(before.ID), 10), Old: before})
	c.Status(http.StatusNoContent)
}

// @Summary Map many users of a vendor from a CSV file
// @Description Each line has a user name of the vendor and the email address of a Studio user. Lines that cannot be used are left out and named in the answer; a user who is mapped already gets the user in the file (Enterprise).
// @Tags vendor-usage
// @Accept json
// @Produce json
// @Param vendor path string true "Vendor"
// @Param file body VendorIdentityImportInput true "CSV"
// @Success 200 {object} VendorIdentityImportResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 413 {object} ErrorResponse
// @Router /vendor-identities/{vendor}/import [post]
// @Security BearerAuth
func (a *API) importVendorIdentities(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	var in VendorIdentityImportInput
	if !identityBody(c, maxIdentityImport, &in, "csv is required") {
		return
	}
	vendor := c.Param("vendor")
	done, err := vendorusage.ImportAccounts(a.service.DB.WithContext(c.Request.Context()), vendor, strings.NewReader(in.CSV))
	if err != nil {
		vendorIdentityError(c, err)
		return
	}
	if done.Mapped > 0 {
		audit.ReportChange(c, audit.Change{Old: identityImport(vendor, done.Before), New: identityImport(vendor, done.After)})
	}
	c.JSON(http.StatusOK, VendorIdentityImportResponse{Mapped: done.Mapped, Unchanged: done.Unchanged, Refused: done.Refused})
}

func identityImport(vendor string, users map[string]uint) *models.VendorIdentityImport {
	out := &models.VendorIdentityImport{Vendor: vendor, Mappings: models.JSONMap{}}
	for id, user := range users {
		out.Mappings[id] = user
	}
	return out
}
