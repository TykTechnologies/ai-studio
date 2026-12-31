package api

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Cost per repository, session and revision (TAS-114), in both editions and
// with agent call tracing off. Repositories and revisions are what the clients
// said.

const (
	// maxRepositoryUsageRows caps the report: clients name the repositories.
	maxRepositoryUsageRows = 1000
	// maxLookupSessions is how many sessions a lookup adds up or lists.
	maxLookupSessions = 100
)

// RepositoryUsageRow is the usage of one repository in one currency.
type RepositoryUsageRow struct {
	// Repository is its address, without credentials. It is null for the sum of
	// others (Other).
	Repository *string `json:"repository"`
	// Other marks the sum of the repositories that are not kept apart: those that
	// cost least on days whose calls are deleted, when there were too many.
	Other            bool    `json:"other"`
	Currency         string  `json:"currency"`
	Requests         int64   `json:"requests"`
	PromptTokens     int64   `json:"prompt_tokens"`
	ResponseTokens   int64   `json:"response_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	Cost             float64 `json:"cost"`
}

// RepositoryUsageReport is the cost per repository. Truncated is set when there
// were more rows than a report holds; the most expensive are kept.
type RepositoryUsageReport struct {
	Rows      []RepositoryUsageRow `json:"rows"`
	Truncated bool                 `json:"truncated,omitempty"`
}

// SessionUsageLookup is what the calls of a session, or for a revision of a
// repository, used.
type SessionUsageLookup struct {
	// Usage has one entry per currency. Each call counts once.
	Usage []CodingSessionUsage `json:"usage"`
	// CodingSessionIDs are the sessions, as in /analytics/coding-sessions/{id}:
	// those that were asked for, or made the calls. At most 100: Truncated is set
	// when there are more. The usage is that of all.
	CodingSessionIDs []uint `json:"coding_session_ids"`
	Truncated        bool   `json:"truncated"`
	UsageGaps
}

// UsageGaps says whether calls are missing in a usage because the retention
// deleted them.
type UsageGaps struct {
	// Incomplete says that calls that could belong to it are deleted by now, so
	// the usage can be too low, or missing: it is not zero cost.
	Incomplete bool `json:"incomplete"`
	// PurgedBefore is the day before which calls are deleted, null when none are.
	PurgedBefore *time.Time `json:"purged_before"`
}

// SessionUsageResponse is a lookup's answer.
type SessionUsageResponse struct {
	Data SessionUsageLookup `json:"data"`
}

// @Summary Get usage by repository
// @Description Spend and tokens for a period per repository and currency, most expensive first, from what the coding agents' clients said they work on. Days whose calls are deleted by the retention count with their daily total. Calls that named no repository are not in it, and neither are guardrail judge calls.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} RepositoryUsageReport
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/repository-usage [get]
// @Security BearerAuth
func (a *API) getRepositoryUsage(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		analyticsBadRequest(c, err.Error())
		return
	}
	if !startDate.Before(endDate) {
		analyticsBadRequest(c, "end_date must not be before start_date")
		return
	}
	rows, err := models.RepositoryUsages(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, maxRepositoryUsageRows+1)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the usage per repository")
		return
	}
	out := RepositoryUsageReport{Rows: []RepositoryUsageRow{}}
	if len(rows) > maxRepositoryUsageRows {
		rows, out.Truncated = rows[:maxRepositoryUsageRows], true
	}
	for _, r := range rows {
		row := RepositoryUsageRow{
			Currency: r.Currency, Requests: r.Requests, PromptTokens: r.PromptTokens, ResponseTokens: r.ResponseTokens,
			CacheWriteTokens: r.CacheWritePromptTokens, CacheReadTokens: r.CacheReadPromptTokens, TotalTokens: r.TotalTokens,
			Cost: r.Cost / recordedCostScale,
		}
		if r.URL != "" {
			row.Repository = &r.URL
		} else {
			row.Other = true
		}
		out.Rows = append(out.Rows, row)
	}
	c.JSON(http.StatusOK, out)
}

// @Summary Look up the usage of a session or a revision
// @Description Tokens and cost of one session, or of the calls for a repository, at one revision or at any. For a session give coding_session_id, or session_id, the id the client sent, which needs permission to read the proxy logs. The totals are those of the session view: a session includes the sessions it started, and each call counts once. Studio joins nothing else: which commits are in a pull request is for the caller to know. Calls that the retention deleted are not in the usage, and incomplete then says so.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param coding_session_id query int false "The session's id in AI Studio"
// @Param session_id query string false "The session's id as the client sent it; needs permission to read the proxy logs"
// @Param app_id query int false "With session_id: only this App's session"
// @Param repository query string false "The repository's address, in any form a client may send"
// @Param revision query string false "With repository: only calls that named this revision; empty for those that named none"
// @Success 200 {object} SessionUsageResponse
// @Failure 400 {object} models.ErrorResponse
// @Failure 403 {object} models.ErrorResponse
// @Failure 404 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/session-usage [get]
// @Security BearerAuth
func (a *API) getSessionUsage(c *gin.Context) {
	unitID, ok := optionalUintQuery(c, "coding_session_id")
	if !ok {
		return
	}
	appID, ok := optionalUintQuery(c, "app_id")
	if !ok {
		return
	}
	session, repository := c.Query("session_id"), c.Query("repository")
	given := 0
	for _, is := range []bool{unitID != nil, session != "", repository != ""} {
		if is {
			given++
		}
	}
	revision, hasRevision := c.GetQuery("revision")
	if given != 1 || hasRevision && repository == "" || appID != nil && session == "" {
		analyticsBadRequest(c, "Give one of coding_session_id, session_id (with app_id if needed) and repository (with revision if needed)")
		return
	}
	if repository != "" {
		var rev *string
		if hasRevision {
			rev = &revision
		}
		a.repositoryLookup(c, repository, rev)
		return
	}
	if session != "" {
		if logs := authz.Read("proxy-logs"); !authz.Can(c, logs) {
			c.JSON(http.StatusForbidden, authz.Denied(logs))
			return
		}
	}

	db := a.service.DB.WithContext(c.Request.Context())
	q := db.Where("type = ?", models.WorkUnitSession)
	if unitID != nil {
		q = q.Where("id = ?", *unitID)
	} else if q = q.Where("external_key = ?", session); appID != nil {
		q = q.Where("app_id = ?", *appID)
	}
	var units []models.WorkUnit
	if err := q.Order("id").Limit(maxLookupSessions + 1).Find(&units).Error; err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to find the session")
		return
	}
	switch {
	case len(units) == 0:
		jsonError(c, http.StatusNotFound, "Not Found", "Session not found")
		return
	case len(units) > maxLookupSessions:
		analyticsBadRequest(c, "Too many sessions have this session_id: add app_id")
		return
	}
	ids := make([]uint, len(units))
	for i, u := range units {
		ids[i] = u.ID
	}
	// The same id in several Apps, or of several users, is several sessions. None
	// of them is a sub-agent's of another, so no call is in two.
	usage, err := models.SessionUsages(db, ids)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the session's usage")
		return
	}
	gaps, err := sessionUsageGaps(db, ids)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to read which calls are deleted")
		return
	}
	answerLookup(c, SessionUsageLookup{CodingSessionIDs: ids, UsageGaps: gaps}, usage)
}

// repositoryLookup answers for a repository. The address is never in an error:
// it can hold a credential.
func (a *API) repositoryLookup(c *gin.Context, repository string, revision *string) {
	address, ok := vcsref.CleanURL(repository)
	if !ok {
		analyticsBadRequest(c, "repository is not the address of a repository on a server")
		return
	}
	if revision != nil {
		clean, ok := vcsref.CleanRevision(*revision)
		if !ok {
			analyticsBadRequest(c, "Invalid revision")
			return
		}
		revision = &clean
	}
	found, err := models.UsageOfRevision(a.service.DB.WithContext(c.Request.Context()), address, revision, maxLookupSessions)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to get the repository's usage")
		return
	}
	gaps, err := usageGaps(a.service.DB.WithContext(c.Request.Context()), func(time.Time) (bool, error) { return found.Purged, nil })
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Failed to read which calls are deleted")
		return
	}
	answerLookup(c, SessionUsageLookup{CodingSessionIDs: append([]uint{}, found.Sessions...), Truncated: found.MoreSessions, UsageGaps: gaps}, found.Usage)
}

// usageGaps asks incomplete only when calls are deleted at all.
func usageGaps(db *gorm.DB, incomplete func(purgedBefore time.Time) (bool, error)) (UsageGaps, error) {
	purgedBefore, err := models.SealedBefore(db)
	if err != nil || purgedBefore.IsZero() {
		return UsageGaps{}, err
	}
	missing, err := incomplete(purgedBefore)
	return UsageGaps{Incomplete: missing, PurgedBefore: &purgedBefore}, err
}

// sessionUsageGaps is the UsageGaps of the sessions' SessionUsages.
func sessionUsageGaps(db *gorm.DB, workUnitIDs []uint) (UsageGaps, error) {
	return usageGaps(db, func(purgedBefore time.Time) (bool, error) {
		first, err := models.SessionsStartedAt(db, workUnitIDs)
		return first.Before(purgedBefore), err
	})
}

// answerLookup adds the usage to out.
func answerLookup(c *gin.Context, out SessionUsageLookup, usage []models.SessionUsage) {
	out.Usage = []CodingSessionUsage{}
	sums := map[string]models.SessionUsage{}
	for _, u := range usage {
		s := sums[u.Currency]
		sums[u.Currency] = models.SessionUsage{
			Currency: u.Currency, Calls: s.Calls + u.Calls, PromptTokens: s.PromptTokens + u.PromptTokens, ResponseTokens: s.ResponseTokens + u.ResponseTokens,
			CacheWriteTokens: s.CacheWriteTokens + u.CacheWriteTokens, CacheReadTokens: s.CacheReadTokens + u.CacheReadTokens,
			TotalTokens: s.TotalTokens + u.TotalTokens, ReasoningTokens: s.ReasoningTokens + u.ReasoningTokens, Cost: s.Cost + u.Cost,
		}
	}
	for _, s := range slices.SortedFunc(maps.Values(sums), func(a, b models.SessionUsage) int { return cmp.Compare(a.Currency, b.Currency) }) {
		out.Usage = append(out.Usage, codingSessionUsage(s))
	}
	c.JSON(http.StatusOK, SessionUsageResponse{Data: out})
}
