package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/retention"
	"github.com/gin-gonic/gin"
)

const defaultRetentionRuns = 20

// retentionService reads the settings and what the purge has stored. The service
// that purges is another one, on the leader.
func (a *API) retentionService() *retention.Service {
	return retention.New(a.service.DB, config.Get("").Performance)
}

// RetentionWarning is something that works with a shorter period but shows less.
type RetentionWarning struct {
	Consumer string `json:"consumer"`
	// BelowDays is the period from which on it shows everything, 0 when any
	// period cuts it short.
	BelowDays int    `json:"below_days"`
	Message   string `json:"message"`
}

// RetentionDatasetSettings is how long one data set is kept.
type RetentionDatasetSettings struct {
	Dataset models.RetentionDataset `json:"dataset" swaggertype:"string" enums:"llm_chat_records,proxy_logs,compliance_events"`
	// RetentionDays is the period that was set, null when everything is kept.
	RetentionDays *int `json:"retention_days"`
	// DaysInEffect is the period the purge uses: longer than retention_days when
	// the minimum has risen since; null when everything is kept.
	DaysInEffect *int `json:"days_in_effect"`
	// MinimumDays is the shortest period allowed, and MinimumSetBy what needs it;
	// empty when it is only the shortest there is.
	MinimumDays  int      `json:"minimum_days"`
	MinimumSetBy []string `json:"minimum_set_by"`
	// ConfirmBelowDays is the period below which a new one needs confirm, null when
	// each does.
	ConfirmBelowDays *int `json:"confirm_below_days"`
	// Warnings are for all periods; the preview has those of one.
	Warnings    []RetentionWarning `json:"warnings"`
	ConfirmedAt *time.Time         `json:"confirmed_at"`
	// LastRuns are the last deletion and, for chat records, the last time that
	// late ones were added to the daily totals; the latest first. A pass that finds
	// nothing to do has no run.
	LastRuns []RetentionRun `json:"last_runs"`
	// UpdatedAt and UpdatedBy are when and by whom it was last saved, null for
	// never. UpdatedByName is empty for a user that was deleted.
	UpdatedAt     *time.Time `json:"updated_at"`
	UpdatedBy     *uint      `json:"updated_by"`
	UpdatedByName string     `json:"updated_by_name"`
}

// RetentionDailyTotals are the UTC days of chat records that have a daily total,
// without which none of a day's records are deleted.
type RetentionDailyTotals struct {
	DaysDone int `json:"days_done"`
	// DaysLeft is how many expired days have none yet, at most: it can include
	// days without records.
	DaysLeft int `json:"days_left"`
}

// RetentionPurge is what the purge does now.
type RetentionPurge struct {
	// State is "off" when everything is kept; "pending" or "overdue" when no
	// replica has reported a pass lately; "running"; "idle" between two passes;
	// "waiting" when nothing is deleted for now; "failed" when the last pass did
	// before it came to the data sets. The failure of one data set is in its
	// last_runs, and the state is "idle" after it.
	State string `json:"state" enums:"off,pending,overdue,running,idle,waiting,failed"`
	// Step is what a running pass does with the records of dataset: "summarising"
	// adds chat records up into daily totals, which comes before "deleting" them.
	// Both are empty between two data sets.
	Step    string                  `json:"step" enums:"summarising,deleting"`
	Dataset models.RetentionDataset `json:"dataset" swaggertype:"string" enums:"llm_chat_records,proxy_logs,compliance_events"`
	// DailyTotals is how far the chat records are added up, null when all of them
	// are kept or when it isn't known.
	DailyTotals *RetentionDailyTotals `json:"daily_totals"`
	// Reason is why it waits or failed. With the state "off" it is about chat
	// records that came late for a day that has its daily total: adding them to it
	// goes on without a period.
	Reason string `json:"reason"`
	// WaitingUntil is when a wait ends by itself, null when something has to be
	// done first.
	WaitingUntil *time.Time `json:"waiting_until"`
	// CheckedAt is when a pass last reported, null for never, and Replica which
	// replica did.
	CheckedAt *time.Time `json:"checked_at"`
	Replica   string     `json:"replica"`
}

// RetentionSettings are the periods and the state of the purge.
type RetentionSettings struct {
	Datasets []RetentionDatasetSettings `json:"datasets"`
	Purge    RetentionPurge             `json:"purge"`
}

// RetentionSettingsResponse is the answer of /retention-settings.
type RetentionSettingsResponse struct {
	Data RetentionSettings `json:"data"`
}

// RetentionPreview is what a period would delete now.
type RetentionPreview struct {
	Dataset models.RetentionDataset `json:"dataset" swaggertype:"string" enums:"llm_chat_records,proxy_logs,compliance_events"`
	Days    int                     `json:"days"`
	// Cutoff is the UTC midnight before which records would be deleted.
	Cutoff time.Time `json:"cutoff"`
	// Oldest is the time of the oldest record that would be deleted, null when
	// there is none or it wasn't found in time.
	Oldest *time.Time `json:"oldest"`
	// Records is how many would be deleted, null when counting took too long. With
	// more_records there are more than that.
	Records     *int64 `json:"records"`
	MoreRecords bool   `json:"more_records"`
	// UpTo says that some of them can stay for now: chat records of a day that has
	// its daily total. Either the purge is about to delete them, or the day needs a
	// repair, and they are deleted once it is repaired.
	UpTo     bool               `json:"up_to"`
	Warnings []RetentionWarning `json:"warnings"`
}

// RetentionPreviewResponse is the answer of /retention-settings/preview.
type RetentionPreviewResponse struct {
	Data RetentionPreview `json:"data"`
}

// RetentionRun is one purge of a data set.
type RetentionRun struct {
	ID      uint                    `json:"id"`
	Dataset models.RetentionDataset `json:"dataset" swaggertype:"string" enums:"llm_chat_records,proxy_logs,compliance_events"`
	// Cutoff is the time before which records were deleted.
	Cutoff time.Time `json:"cutoff"`
	// Method is "batch", or "late" for chat records that came after their day was
	// summarised.
	Method      string    `json:"method" enums:"batch,late"`
	RowsRemoved int64     `json:"rows_removed"`
	StartedAt   time.Time `json:"started_at"`
	// DurationMS is null while it runs, and when Studio stopped during it.
	DurationMS *int64 `json:"duration_ms"`
	// Outcome is "stopped" when there was more to do, which a later run goes on
	// with.
	Outcome string `json:"outcome" enums:"running,done,stopped,failed,interrupted"`
	// Error can hold SQL that repairs the problem.
	Error string `json:"error"`
}

// RetentionRunList is the answer of /retention-runs.
type RetentionRunList struct {
	Data []RetentionRun `json:"data"`
}

// RetentionRemoved says, for each data set, before which UTC midnight records were
// deleted; null when none were. Adding chat records up into daily totals deletes
// none.
type RetentionRemoved struct {
	LLMChatRecords   *time.Time `json:"llm_chat_records"`
	ProxyLogs        *time.Time `json:"proxy_logs"`
	ComplianceEvents *time.Time `json:"compliance_events"`
}

// RetentionRemovedResponse is the answer of /retention-removed.
type RetentionRemovedResponse struct {
	Data RetentionRemoved `json:"data"`
}

// RetentionSettingInput is the body of PUT /retention-settings/{dataset}. The
// period and updated_at are required, and can be null.
type RetentionSettingInput struct {
	// RetentionDays is the new period, null to keep everything.
	RetentionDays json.RawMessage `json:"retention_days" swaggertype:"integer" extensions:"x-nullable"`
	// UpdatedAt is the updated_at of the setting when it was read, null for one
	// that was never saved.
	UpdatedAt json.RawMessage `json:"updated_at" swaggertype:"string" format:"date-time" extensions:"x-nullable"`
	// Confirm is the consent to delete records that can't be restored. A period
	// needs it when there was none or a longer one, and always for
	// compliance_events.
	Confirm bool `json:"confirm"`
}

// RetentionSettingResponse is the answer of PUT /retention-settings/{dataset}.
type RetentionSettingResponse struct {
	Data RetentionDatasetSettings `json:"data"`
}

func retentionError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, retention.ErrInvalid):
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	case errors.Is(err, retention.ErrChanged):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
		return
	}
	logger.Errorf("%s %s: %v", c.Request.Method, c.Request.URL.Path, err)
	jsonError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
}

func retentionWarnings(warnings []retention.Warning) []RetentionWarning {
	out := make([]RetentionWarning, len(warnings))
	for i, w := range warnings {
		out[i] = RetentionWarning{Consumer: string(w.Consumer), BelowDays: w.Below, Message: w.Message}
	}
	return out
}

// utcOrNil is t in UTC, nil for the zero time.
func utcOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// @Summary Get how long records are kept
// @Description How long chat records, proxy logs and compliance events are kept, the shortest period allowed and what needs it, and what the purge does now. By default everything is kept. The purge deletes whole UTC days, so a record is kept for at least the period. Full administrators only.
// @Tags retention
// @Produce json
// @Success 200 {object} RetentionSettingsResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /retention-settings [get]
// @Security BearerAuth
func (a *API) getRetentionSettings(c *gin.Context) {
	ctx, svc := c.Request.Context(), a.retentionService()
	periods, err := svc.Periods(ctx)
	if err != nil {
		retentionError(c, err)
		return
	}
	status, err := svc.Status(ctx)
	if err != nil {
		retentionError(c, err)
		return
	}
	datasets, err := a.retentionDatasets(c, svc, periods)
	if err != nil {
		retentionError(c, err)
		return
	}
	out := RetentionSettings{Datasets: datasets, Purge: RetentionPurge{
		State: status.State, Step: status.Step, Dataset: status.Dataset, Reason: status.Reason, WaitingUntil: status.WaitingUntil, CheckedAt: utcOrNil(status.CheckedAt), Replica: status.Node,
	}}
	if t := status.Totals; t != nil {
		out.Purge.DailyTotals = &RetentionDailyTotals{DaysDone: t.Done, DaysLeft: t.Left}
	}
	c.JSON(http.StatusOK, RetentionSettingsResponse{Data: out})
}

func (a *API) retentionDatasets(c *gin.Context, svc *retention.Service, periods []retention.Period) ([]RetentionDatasetSettings, error) {
	names, err := a.retentionUserNames(c, periods)
	if err != nil {
		return nil, err
	}
	out := make([]RetentionDatasetSettings, 0, len(periods))
	for _, p := range periods {
		runs, err := svc.LastRuns(c.Request.Context(), p.Dataset)
		if err != nil {
			return nil, err
		}
		d := RetentionDatasetSettings{
			Dataset: p.Dataset, RetentionDays: p.RetentionDays, DaysInEffect: p.InEffect,
			MinimumDays: p.Limits.Minimum, MinimumSetBy: []string{}, Warnings: retentionWarnings(p.Limits.Warnings),
			ConfirmBelowDays: p.ConfirmBelow, ConfirmedAt: p.ConfirmedAt, UpdatedAt: utcOrNil(p.UpdatedAt), UpdatedBy: p.UpdatedBy, LastRuns: retentionRuns(runs),
		}
		for _, consumer := range p.Limits.SetBy {
			d.MinimumSetBy = append(d.MinimumSetBy, string(consumer))
		}
		if p.UpdatedBy != nil {
			d.UpdatedByName = names[*p.UpdatedBy]
		}
		out = append(out, d)
	}
	return out, nil
}

// @Summary Set how long a data set is kept
// @Description Chat records, proxy logs or compliance events older than the period are deleted, and can't be restored. The purge looks every 10 minutes and deletes whole UTC days. Chat records are first added up into daily totals, so their deletion can start later. null keeps everything from then on. A period must not be shorter than minimum_days. One for a data set that had none, or that is shorter than before, needs confirm, and so does any period for compliance_events. /retention-settings/preview says what would be deleted. 409 when the setting was changed since updated_at. A 500 says so when the setting was saved nevertheless. Full administrators only.
// @Tags retention
// @Accept json
// @Produce json
// @Param dataset path string true "Data set" Enums(llm_chat_records, proxy_logs, compliance_events)
// @Param setting body RetentionSettingInput true "Setting"
// @Success 200 {object} RetentionSettingResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /retention-settings/{dataset} [put]
// @Security BearerAuth
func (a *API) updateRetentionSetting(c *gin.Context) {
	var in RetentionSettingInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	// Left out isn't null: a request without the period must not change it.
	change := retention.Change{Dataset: models.RetentionDataset(c.Param("dataset")), Confirm: in.Confirm, Seen: &time.Time{}}
	if in.RetentionDays == nil || json.Unmarshal(in.RetentionDays, &change.Days) != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "retention_days is required: a whole number of days, or null to keep everything")
		return
	}
	if in.UpdatedAt == nil || !bytes.Equal(in.UpdatedAt, []byte("null")) && json.Unmarshal(in.UpdatedAt, change.Seen) != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "updated_at is required: that of the setting when it was read, null when it was never saved")
		return
	}
	// Never from the request: this is who answers for what is deleted.
	if id := currentUserID(c); id != 0 {
		change.By = &id
	}
	svc := a.retentionService()
	saved, err := svc.Save(c.Request.Context(), change)
	if err != nil {
		retentionError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: string(change.Dataset), Old: &saved.Before, New: &saved.After})
	periods, err := svc.Periods(c.Request.Context())
	var datasets []RetentionDatasetSettings
	if err == nil {
		periods = slices.DeleteFunc(periods, func(p retention.Period) bool { return p.Dataset != change.Dataset })
		datasets, err = a.retentionDatasets(c, svc, periods)
	}
	if err != nil {
		// Not as if nothing had happened: the deletion is about to start.
		logger.Errorf("Retention: reading the setting of %s back after it was saved: %v", change.Dataset, err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "The setting was saved and is in effect, but it could not be read back.")
		return
	}
	c.JSON(http.StatusOK, RetentionSettingResponse{Data: datasets[0]})
}

func (a *API) retentionUserNames(c *gin.Context, periods []retention.Period) (map[uint]string, error) {
	var ids []uint
	for _, p := range periods {
		if p.UpdatedBy != nil {
			ids = append(ids, *p.UpdatedBy)
		}
	}
	names := map[uint]string{}
	if len(ids) == 0 {
		return names, nil
	}
	var users []models.User
	if err := a.service.DB.WithContext(c.Request.Context()).Select("id", "name").Where("id IN ?", ids).Find(&users).Error; err != nil {
		return nil, err
	}
	for _, u := range users {
		names[u.ID] = u.Name
	}
	return names, nil
}

// @Summary Preview what a retention period would delete
// @Description How many records the purge would delete now, and from when, if a data set were kept for that many days. Changes nothing. It counts up to 1,000,000 records, and stops after 2 seconds: records is null then. up_to is true when some of the chat records counted can stay for now: those of a day that has its daily total are deleted next, or, when the day needs a repair, once it is repaired. Full administrators only.
// @Tags retention
// @Produce json
// @Param dataset query string true "Data set" Enums(llm_chat_records, proxy_logs, compliance_events)
// @Param days query int true "Period in days"
// @Success 200 {object} RetentionPreviewResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /retention-settings/preview [get]
// @Security BearerAuth
func (a *API) previewRetention(c *gin.Context) {
	days, err := strconv.Atoi(c.Query("days"))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "days must be a whole number")
		return
	}
	dataset := models.RetentionDataset(c.Query("dataset"))
	p, err := a.retentionService().Preview(c.Request.Context(), dataset, days)
	if err != nil {
		retentionError(c, err)
		return
	}
	c.JSON(http.StatusOK, RetentionPreviewResponse{Data: retentionPreview(dataset, p)})
}

func retentionPreview(dataset models.RetentionDataset, p retention.Preview) RetentionPreview {
	return RetentionPreview{
		Dataset: dataset, Days: p.Days, Cutoff: p.Cutoff, Oldest: p.Oldest, Records: p.Records, MoreRecords: p.More, UpTo: p.UpTo, Warnings: retentionWarnings(p.Warnings),
	}
}

// @Summary List the last purges
// @Description The last runs that had something to delete or failed, the latest first. A pass that finds nothing to do has none. An error can hold SQL that repairs the problem. Full administrators only.
// @Tags retention
// @Produce json
// @Param dataset query string false "Only this data set" Enums(llm_chat_records, proxy_logs, compliance_events)
// @Param limit query int false "How many (default 20, at most 100)"
// @Success 200 {object} RetentionRunList
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /retention-runs [get]
// @Security BearerAuth
func (a *API) listRetentionRuns(c *gin.Context) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(defaultRetentionRuns)))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "limit must be a whole number")
		return
	}
	runs, err := a.retentionService().Runs(c.Request.Context(), models.RetentionDataset(c.Query("dataset")), limit)
	if err != nil {
		retentionError(c, err)
		return
	}
	c.JSON(http.StatusOK, RetentionRunList{Data: retentionRuns(runs)})
}

func retentionRuns(runs []models.RetentionRun) []RetentionRun {
	out := make([]RetentionRun, len(runs))
	for i, r := range runs {
		out[i] = RetentionRun{ID: r.ID, Dataset: r.Dataset, Cutoff: r.Cutoff.UTC(), Method: r.Method, RowsRemoved: r.RowsRemoved,
			StartedAt: r.StartedAt.UTC(), Outcome: r.Outcome, Error: r.Error}
		if r.Outcome != models.RetentionRunning && r.Outcome != models.RetentionInterrupted {
			out[i].DurationMS = &runs[i].DurationMS
		}
	}
	return out
}

// @Summary Get before when records were removed by retention
// @Description For each data set, the UTC midnight before which records were deleted, null when none were. Pages that list records say so for a period that reaches further back. Every administrator can read it.
// @Tags retention
// @Produce json
// @Success 200 {object} RetentionRemovedResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /retention-removed [get]
// @Security BearerAuth
func (a *API) getRetentionRemoved(c *gin.Context) {
	before, err := a.retentionService().RemovedBefore(c.Request.Context())
	if err != nil {
		retentionError(c, err)
		return
	}
	c.JSON(http.StatusOK, RetentionRemovedResponse{Data: RetentionRemoved{
		LLMChatRecords:   utcOrNil(before[models.RetentionChatRecords]),
		ProxyLogs:        utcOrNil(before[models.RetentionProxyLogs]),
		ComplianceEvents: utcOrNil(before[models.RetentionComplianceEvents]),
	}})
}
