package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// The connectors that import what vendors of coding agents report about their
// use and cost (Enterprise, TAS-112).

// vendorTestTimeout is how long a test of a connector can take.
const vendorTestTimeout = 45 * time.Second

// VendorConnectorInput is the body of POST /vendor-connectors.
type VendorConnectorInput struct {
	// Vendor is the id of one of the vendors in the list's answer.
	Vendor string `json:"vendor" binding:"required"`
	Name   string `json:"name" binding:"required"`
	// APIKey is the vendor's key, or a secret as $SECRET/NAME. It is never
	// returned.
	APIKey string `json:"api_key" binding:"required"`
	// Config are the vendor's other settings. They are returned, so a value that
	// looks like a credential is refused.
	Config map[string]string `json:"config"`
	// AnotherAccount confirms that the connector reads another account than those of
	// the vendor that exist. It is needed for a second connector of a vendor without
	// a setting that says which account it is.
	AnotherAccount bool `json:"another_account"`
}

// VendorConnectorUpdate is the body of PATCH /vendor-connectors/{id}. What is not
// in it stays as it is.
type VendorConnectorUpdate struct {
	Name   *string           `json:"name"`
	APIKey *string           `json:"api_key"`
	Config map[string]string `json:"config"`
}

// VendorConnector is a connector, without its key.
type VendorConnector struct {
	ID     uint              `json:"id"`
	Vendor string            `json:"vendor"`
	Name   string            `json:"name"`
	Config map[string]string `json:"config"`
	Paused bool              `json:"paused"`
	// ImportedThrough is the last UTC day that was imported, as 2026-12-31, null
	// before the first.
	ImportedThrough *string `json:"imported_through"`
	// LastRunAt is when the last run started, null while one is due.
	LastRunAt *time.Time `json:"last_run_at"`
	// LastError is why the last run stopped, "" if it did not.
	LastError string    `json:"last_error"`
	CreatedAt time.Time `json:"created_at"`
}

// VendorConnectorDuplicate are the names of connectors that read the same account of
// a vendor. What they import counts more than once, so all but one have to go.
type VendorConnectorDuplicate struct {
	Vendor     string   `json:"vendor"`
	VendorName string   `json:"vendor_name"`
	Connectors []string `json:"connectors"`
}

// VendorConnectorVendor is a vendor that a connector can be made for.
type VendorConnectorVendor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// KeyHelp says which key is needed, and Notes what the vendor cannot report.
	KeyHelp string              `json:"key_help"`
	Notes   []string            `json:"notes"`
	Config  []vendorusage.Field `json:"config"`
	// NoEmail: the vendor reports user names, which are mapped to Studio users
	// with /vendor-identities.
	NoEmail bool `json:"no_email"`
}

// VendorConnectorsResponse is the answer of GET /vendor-connectors.
type VendorConnectorsResponse struct {
	Data    []VendorConnector       `json:"data"`
	Vendors []VendorConnectorVendor `json:"vendors"`
	// Duplicates are connectors with the same account.
	Duplicates []VendorConnectorDuplicate `json:"duplicates"`
}

// VendorConnectorResponse is one connector.
type VendorConnectorResponse struct {
	Data VendorConnector `json:"data"`
}

// VendorConnectorTest is the answer of POST /vendor-connectors/{id}/test.
type VendorConnectorTest struct {
	OK bool `json:"ok"`
	// Error is why it does not work, "" if it does.
	Error string `json:"error"`
}

func vendorConnector(c *models.VendorConnector) VendorConnector {
	out := VendorConnector{ID: c.ID, Vendor: c.Vendor, Name: c.Name, Config: map[string]string{}, Paused: c.Paused, LastRunAt: c.LastRunAt, LastError: c.LastError, CreatedAt: c.CreatedAt}
	for k, v := range c.Config {
		out.Config[k], _ = v.(string)
	}
	if c.ImportedThrough != nil {
		day := c.ImportedThrough.Format(time.DateOnly)
		out.ImportedThrough = &day
	}
	return out
}

func vendorConnectorDuplicates(connectors []models.VendorConnector) []VendorConnectorDuplicate {
	out := []VendorConnectorDuplicate{}
	for _, same := range vendorusage.SameAccount(connectors) {
		d := VendorConnectorDuplicate{Vendor: same[0].Vendor, VendorName: vendorUsageName(same[0].Vendor)}
		for _, c := range same {
			d.Connectors = append(d.Connectors, c.Name)
		}
		out = append(out, d)
	}
	return out
}

// vendorConnectorsEnterprise answers 402 and false in Community Edition.
func vendorConnectorsEnterprise(c *gin.Context) bool {
	if !config.IsEnterprise() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired("Vendor usage needs the Enterprise Edition"))
		return false
	}
	return true
}

func vendorConnectorError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", "there is no such connector")
	case errors.Is(err, vendorusage.ErrSameAccount):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, vendorusage.ErrInvalid):
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, models.ErrVendorKeyUnusable):
		jsonError(c, http.StatusConflict, "Conflict", "the key cannot be stored: TYK_AI_SECRET_KEY has to be set")
	default:
		logger.Errorf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
}

// vendorConnectorID answers and returns false for Community Edition and for an id
// that is none.
func vendorConnectorID(c *gin.Context) (uint, bool) {
	if !vendorConnectorsEnterprise(c) {
		return 0, false
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		vendorConnectorError(c, gorm.ErrRecordNotFound)
		return 0, false
	}
	return uint(id), true
}

// vendorConnectorChanged puts a change on the audit record. The key's column is
// redacted there.
func vendorConnectorChanged(c *gin.Context, id uint, before, after *models.VendorConnector) {
	change := audit.Change{ID: strconv.FormatUint(uint64(id), 10)}
	if before != nil {
		change.Old = before
	}
	if after != nil {
		change.New = after
	}
	audit.ReportChange(c, change)
}

// @Summary List the vendor usage connectors
// @Description Each reads the use and cost of coding agents that a vendor reports, one UTC day at a time, with the vendors that a connector can be made for (Enterprise).
// @Tags vendor-usage
// @Produce json
// @Success 200 {object} VendorConnectorsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /vendor-connectors [get]
// @Security BearerAuth
func (a *API) listVendorConnectors(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	connectors, err := vendorusage.List(a.service.DB.WithContext(c.Request.Context()))
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	out := VendorConnectorsResponse{Data: []VendorConnector{}, Vendors: []VendorConnectorVendor{}, Duplicates: vendorConnectorDuplicates(connectors)}
	for i := range connectors {
		out.Data = append(out.Data, vendorConnector(&connectors[i]))
	}
	for _, v := range vendorusage.Vendors() {
		fields := v.Config
		if fields == nil {
			fields = []vendorusage.Field{}
		}
		out.Vendors = append(out.Vendors, VendorConnectorVendor{ID: v.ID, Name: v.Name, KeyHelp: v.KeyHelp, Notes: v.Notes, Config: fields, NoEmail: v.NoEmail})
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Add a vendor usage connector
// @Description The import starts within a minute or two, with the 30 days before. A key given as $SECRET/NAME needs the right to read that secret. A second connector for the same account of a vendor is refused with 409; if no setting says which account it is, another_account confirms that it is another one (Enterprise).
// @Tags vendor-usage
// @Accept json
// @Produce json
// @Param connector body VendorConnectorInput true "Connector"
// @Success 201 {object} VendorConnectorResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /vendor-connectors [post]
// @Security BearerAuth
func (a *API) createVendorConnector(c *gin.Context) {
	if !vendorConnectorsEnterprise(c) {
		return
	}
	var in VendorConnectorInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "vendor, name and api_key are required, and config has texts only")
		return
	}
	if !a.requireSecretRefsIn(c, 0, nil, map[string]string{"api_key": strings.TrimSpace(in.APIKey)}) {
		return
	}
	created, err := vendorusage.Create(a.service.DB.WithContext(c.Request.Context()), in.Vendor, vendorusage.Input{Name: &in.Name, APIKey: &in.APIKey, Config: in.Config, AnotherAccount: in.AnotherAccount})
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	vendorConnectorChanged(c, created.ID, nil, created)
	c.JSON(http.StatusCreated, VendorConnectorResponse{Data: vendorConnector(created)})
}

// @Summary Change a vendor usage connector
// @Description With another key or setting, it runs again within a minute or two. What was imported stays. An account that another connector reads is refused with 409 (Enterprise).
// @Tags vendor-usage
// @Accept json
// @Produce json
// @Param id path int true "Connector ID"
// @Param connector body VendorConnectorUpdate true "What changes"
// @Success 200 {object} VendorConnectorResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /vendor-connectors/{id} [patch]
// @Security BearerAuth
func (a *API) updateVendorConnector(c *gin.Context) {
	id, ok := vendorConnectorID(c)
	if !ok {
		return
	}
	var in VendorConnectorUpdate
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "name and api_key are texts, and config has texts only")
		return
	}
	if in.APIKey != nil && !a.requireSecretRefsIn(c, 0, nil, map[string]string{"api_key": strings.TrimSpace(*in.APIKey)}) {
		return
	}
	before, after, err := vendorusage.Update(a.service.DB.WithContext(c.Request.Context()), id, vendorusage.Input{Name: in.Name, APIKey: in.APIKey, Config: in.Config})
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	vendorConnectorChanged(c, id, before, after)
	c.JSON(http.StatusOK, VendorConnectorResponse{Data: vendorConnector(after)})
}

// @Summary Delete a vendor usage connector
// @Description Also deletes the use and cost that it imported (Enterprise).
// @Tags vendor-usage
// @Param id path int true "Connector ID"
// @Success 204
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-connectors/{id} [delete]
// @Security BearerAuth
func (a *API) deleteVendorConnector(c *gin.Context) {
	id, ok := vendorConnectorID(c)
	if !ok {
		return
	}
	before, err := vendorusage.Delete(a.service.DB.WithContext(c.Request.Context()), id)
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	vendorConnectorChanged(c, id, before, nil)
	c.Status(http.StatusNoContent)
}

// @Summary Pause a vendor usage connector
// @Tags vendor-usage
// @Produce json
// @Param id path int true "Connector ID"
// @Success 200 {object} VendorConnectorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-connectors/{id}/pause [post]
// @Security BearerAuth
func (a *API) pauseVendorConnector(c *gin.Context) { a.setVendorConnectorPaused(c, true) }

// @Summary Resume a vendor usage connector
// @Description The next run also imports the days that were missed (Enterprise).
// @Tags vendor-usage
// @Produce json
// @Param id path int true "Connector ID"
// @Success 200 {object} VendorConnectorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-connectors/{id}/resume [post]
// @Security BearerAuth
func (a *API) resumeVendorConnector(c *gin.Context) { a.setVendorConnectorPaused(c, false) }

func (a *API) setVendorConnectorPaused(c *gin.Context, paused bool) {
	id, ok := vendorConnectorID(c)
	if !ok {
		return
	}
	before, after, err := vendorusage.SetPaused(a.service.DB.WithContext(c.Request.Context()), id, paused)
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	vendorConnectorChanged(c, id, before, after)
	c.JSON(http.StatusOK, VendorConnectorResponse{Data: vendorConnector(after)})
}

// @Summary Test a vendor usage connector
// @Description Asks the vendor for the smallest answer that shows whether the import would work, and stores nothing (Enterprise).
// @Tags vendor-usage
// @Produce json
// @Param id path int true "Connector ID"
// @Success 200 {object} VendorConnectorTest
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-connectors/{id}/test [post]
// @Security BearerAuth
func (a *API) testVendorConnector(c *gin.Context) {
	id, ok := vendorConnectorID(c)
	if !ok {
		return
	}
	db := a.service.DB.WithContext(c.Request.Context())
	connector, err := vendorusage.Get(db, id)
	if err != nil {
		vendorConnectorError(c, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), vendorTestTimeout)
	defer cancel()
	out := VendorConnectorTest{OK: true}
	if err := vendorusage.Test(ctx, connector); err != nil {
		out = VendorConnectorTest{Error: err.Error()}
		if errors.Is(err, context.DeadlineExceeded) {
			out.Error = "the vendor did not answer in time"
		}
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Run a vendor usage connector now
// @Description The import runs it within a minute or two, instead of on the next day (Enterprise).
// @Tags vendor-usage
// @Param id path int true "Connector ID"
// @Success 202
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /vendor-connectors/{id}/run [post]
// @Security BearerAuth
func (a *API) runVendorConnector(c *gin.Context) {
	id, ok := vendorConnectorID(c)
	if !ok {
		return
	}
	if err := vendorusage.RunSoon(a.service.DB.WithContext(c.Request.Context()), id); err != nil {
		vendorConnectorError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}
