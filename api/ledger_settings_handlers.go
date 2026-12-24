package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
	"github.com/gin-gonic/gin"
)

// LedgerSettingsInput is the body of PUT /ledger-settings. The switch and the
// retention are required.
type LedgerSettingsInput struct {
	Enabled *bool `json:"enabled" binding:"required"`
	// RetentionDays is how long the raw ledger is kept, from 1 to
	// max_retention_days.
	RetentionDays *int `json:"retention_days" binding:"required"`
	// TaxonomyVersionID is the id of the published taxonomy version new calls
	// are classified by, 0 for the starter taxonomy's current one. Without it
	// the setting stays as it is.
	TaxonomyVersionID *uint `json:"taxonomy_version_id"`
	// ClassifierLLMID is the LLM that is asked for the category of blocks the
	// rules leave open, 0 for none. It must be active, have no namespace, and
	// have a decision model as its default model. It gets content only from
	// calls to LLMs whose privacy score is not higher than its own; an LLM
	// without a score counts as 0, the least sensitive. Without it the setting
	// stays as it is.
	ClassifierLLMID *uint `json:"classifier_llm_id"`
	// ClassifierSample is the share of those blocks it is asked about, above 0
	// and up to 1. Without it the setting stays as it is.
	ClassifierSample *float64 `json:"classifier_sample"`
	// Archive is where the raw rows of a day are archived before they expire. An
	// empty object switches it off: expired days are then removed without being
	// archived. Without it the setting stays as it is.
	Archive *LedgerArchiveInput `json:"archive"`
}

// LedgerArchiveInput is an S3 bucket, or one of a store with the same API.
type LedgerArchiveInput struct {
	Bucket string `json:"bucket"`
	// Prefix comes before the path of every object.
	Prefix string `json:"prefix"`
	// Region is required, also for stores that are not AWS.
	Region string `json:"region"`
	// Endpoint is the URL of a store that is not AWS, such as
	// https://s3.example.com.
	Endpoint string `json:"endpoint"`
	// PathStyle puts the bucket in the path and not in the host name.
	PathStyle bool `json:"path_style"`
	// AccessKeyID and SecretAccessKey are secrets, as $SECRET/NAME.
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
}

// LedgerArchive is the archive in effect.
type LedgerArchive struct {
	// ID is a part of the path of every object, after the prefix.
	ID string `json:"id"`
	LedgerArchiveInput
}

// LedgerSettings are the context ledger's settings in effect.
type LedgerSettings struct {
	Enabled       bool `json:"enabled"`
	RetentionDays int  `json:"retention_days"`
	// MaxRetentionDays is the longest retention this database allows.
	MaxRetentionDays int `json:"max_retention_days"`
	// TaxonomyVersionID is the taxonomy version new calls are classified by,
	// 0 for the starter taxonomy's current one.
	TaxonomyVersionID uint `json:"taxonomy_version_id"`
	// ClassifierLLMID is the LLM that is asked for the category of blocks the
	// rules leave open, 0 for none.
	ClassifierLLMID uint `json:"classifier_llm_id"`
	// ClassifierSample is the share of those blocks it is asked about.
	ClassifierSample float64 `json:"classifier_sample"`
	// Archive is where raw rows are archived before they expire, null for
	// nowhere.
	Archive *LedgerArchive `json:"archive"`
	// Database is "postgres" or "sqlite".
	Database string `json:"database"`
	// UpdatedAt is when they were last saved, null for never.
	UpdatedAt *time.Time `json:"updated_at"`
}

// LedgerSettingsResponse is the answer of /ledger-settings.
type LedgerSettingsResponse struct {
	Data LedgerSettings `json:"data"`
}

func (a *API) writeLedgerSettings(c *gin.Context, s models.LedgerSettings) {
	out := LedgerSettings{Enabled: s.Enabled, RetentionDays: s.RetentionDays,
		MaxRetentionDays: ledger.MaxRetentionDays(a.service.DB), Database: a.service.DB.Dialector.Name(),
		TaxonomyVersionID: s.TaxonomyVersionID, ClassifierSample: s.ClassifierSample}
	if s.ClassifierLLMID != nil {
		out.ClassifierLLMID = *s.ClassifierLLMID
	}
	archive, err := models.ParseLedgerArchive(s.Archive)
	if err != nil {
		logger.Errorf("Context ledger settings: %v", err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the stored archive setting cannot be read; save an empty archive to switch it off")
		return
	}
	if archive != nil {
		out.Archive = &LedgerArchive{ID: archive.ID, LedgerArchiveInput: LedgerArchiveInput{
			Bucket: archive.Bucket, Prefix: archive.Prefix, Region: archive.Region, Endpoint: archive.Endpoint,
			PathStyle: archive.PathStyle, AccessKeyID: archive.AccessKeyID, SecretAccessKey: archive.SecretAccessKey}}
	}
	if !s.UpdatedAt.IsZero() {
		at := s.UpdatedAt.UTC()
		out.UpdatedAt = &at
	}
	c.JSON(http.StatusOK, LedgerSettingsResponse{Data: out})
}

// LedgerClassifierResponse is the answer of GET /ledger-classifier.
type LedgerClassifierResponse struct {
	Data ledger.ClassifierReport `json:"data"`
}

// @Summary Get what the context ledger's classifier costs and leaves out
// @Description For the last 7 UTC days, today included: the LLMs that can be the classifier, each with an estimate of what it would cost without sampling; the calls and cost of the one in the settings; and the blocks it did not get. The estimate is the price of the input of one call for each recorded block it would be asked about. cost is null without a model price. Full administrators only (Enterprise).
// @Tags ledger
// @Produce json
// @Success 200 {object} LedgerClassifierResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /ledger-classifier [get]
// @Security BearerAuth
func (a *API) getLedgerClassifier(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	report, err := ledger.ReportClassifier(a.service.DB.WithContext(c.Request.Context()), time.Now())
	if err != nil {
		ledgerSettingsError(c, err)
		return
	}
	c.JSON(http.StatusOK, LedgerClassifierResponse{Data: report})
}

// ledgerSettingsEnterprise answers 402 and false in Community Edition.
func ledgerSettingsEnterprise(c *gin.Context) bool {
	if !config.IsEnterprise() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired("The context ledger needs the Enterprise Edition"))
		return false
	}
	return true
}

func ledgerSettingsError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ledger.ErrInvalidSettings):
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
	default:
		logger.Errorf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
}

// @Summary Get the context ledger's settings
// @Description Whether Microgateways record the context ledger, and how many days its raw rows are kept. Off, with the default retention, until saved. Full administrators only (Enterprise).
// @Tags ledger
// @Produce json
// @Success 200 {object} LedgerSettingsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /ledger-settings [get]
// @Security BearerAuth
func (a *API) getLedgerSettings(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	s, err := ledger.Settings(a.service.DB.WithContext(c.Request.Context()))
	if err != nil {
		ledgerSettingsError(c, err)
		return
	}
	a.writeLedgerSettings(c, s)
}

// @Summary Replace the context ledger's settings
// @Description Edges get a change of the switch, the taxonomy or the classifier with their next configuration push. Switching the ledger off keeps the raw rows until the retention removes them. A shorter retention removes the older rows a whole UTC day at a time, so a row can stay up to about a day longer. The longest retention is 30 days, and 3 on SQLite. taxonomy_version_id is optional and takes a published version; it applies to new calls only, and stored calls keep the version they were classified with. classifier_llm_id and classifier_sample are optional too: Microgateways send the text of blocks the rules leave open to that LLM, only from calls to LLMs whose privacy score is not higher than its own. archive is optional: with one, the raw rows of a day are archived before they expire, and stay in the database for as long as that fails. Full administrators only (Enterprise).
// @Tags ledger
// @Accept json
// @Produce json
// @Param settings body LedgerSettingsInput true "Settings"
// @Success 200 {object} LedgerSettingsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /ledger-settings [put]
// @Security BearerAuth
func (a *API) updateLedgerSettings(c *gin.Context) {
	if !ledgerSettingsEnterprise(c) {
		return
	}
	var in LedgerSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	more := ledger.Optional{TaxonomyVersionID: in.TaxonomyVersionID, ClassifierLLMID: in.ClassifierLLMID, ClassifierSample: in.ClassifierSample}
	if in.Archive != nil {
		if !a.requireLedgerArchiveSecrets(c, *in.Archive) {
			return
		}
		more.Archive = &models.LedgerArchive{Bucket: in.Archive.Bucket, Prefix: in.Archive.Prefix, Region: in.Archive.Region, Endpoint: in.Archive.Endpoint,
			PathStyle: in.Archive.PathStyle, AccessKeyID: in.Archive.AccessKeyID, SecretAccessKey: in.Archive.SecretAccessKey}
	}
	before, after, err := ledger.Save(a.service.DB.WithContext(c.Request.Context()), *in.Enabled, *in.RetentionDays, more)
	if err != nil {
		ledgerSettingsError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: "1", Old: &before, New: &after})
	if a.service.SystemEvents != nil {
		a.service.SystemEvents.EmitLedgerSettingsChanged(currentUserID(c))
	}
	a.writeLedgerSettings(c, after)
}

// requireLedgerArchiveSecrets refuses (403) secrets that the caller may not use.
// They are checked again when they go to another store.
func (a *API) requireLedgerArchiveSecrets(c *gin.Context, in LedgerArchiveInput) bool {
	keys := func(id, secret string) map[string]string {
		return map[string]string{"access_key_id": id, "secret_access_key": secret}
	}
	old := map[string]string{}
	s, err := ledger.Settings(a.service.DB.WithContext(c.Request.Context()))
	if err != nil {
		ledgerSettingsError(c, err)
		return false
	}
	// One that cannot be read has no keys to compare with.
	if now, err := models.ParseLedgerArchive(s.Archive); err == nil && now != nil && now.Endpoint == ledger.ArchiveEndpoint(in.Endpoint) {
		old = keys(now.AccessKeyID, now.SecretAccessKey)
	}
	return a.requireSecretRefsIn(c, 0, old, keys(in.AccessKeyID, in.SecretAccessKey))
}
