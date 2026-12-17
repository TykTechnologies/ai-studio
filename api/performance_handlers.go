package api

import (
	"errors"
	"net/http"
	"sort"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/performance"
)

// LLM performance analytics (TAS-135): read-only views of the hourly
// performance rollups (services/performance). Access follows read on the
// LLM (read-global, features/Workspaces.md D4) or the model router
// (Workspace-scoped), not analytics:read.

// performanceReader is the reader on the API's database with the installed
// PERFORMANCE_* settings (defaults without any).
func (a *API) performanceReader() *performance.Reader {
	a.perfReaderOnce.Do(func() {
		var conf config.PerformanceConfig
		if c := config.Installed(); c != nil {
			conf = c.Performance
		}
		a.perfReader = performance.NewReader(a.service.DB, conf)
	})
	return a.perfReader
}

// performanceWindow reads start_date, end_date (YYYY-MM-DD, end inclusive)
// and percentile (50, 90, 95, 99; default 95), clamped to the retention.
// It answers 400 and returns false on a bad value.
func (a *API) performanceWindow(c *gin.Context) (performance.Window, bool) {
	from, to, err := getDateRange(c)
	if err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return performance.Window{}, false
	}
	pct := performance.DefaultPercentile
	if v := c.Query("percentile"); v != "" {
		if pct, err = strconv.Atoi(v); err != nil || !performance.ValidPercentile(pct) {
			simpleError(c, http.StatusBadRequest, "Bad Request", performance.ErrBadPercentile.Error())
			return performance.Window{}, false
		}
	}
	w, err := a.performanceReader().Window(c.Request.Context(), from, to, pct)
	if err != nil {
		performanceError(c, err)
		return w, false
	}
	return w, true
}

func performanceError(c *gin.Context, err error) {
	logger.Errorf("performance analytics: %v", err)
	simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
}

// performanceLLMFilter is the rollup filter of the LLM named by :id and the
// optional model query parameter. It answers 400 or 404 and returns false
// when there is no such LLM.
func (a *API) performanceLLMFilter(c *gin.Context) (performance.Filter, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "Invalid LLM ID")
		return performance.Filter{}, false
	}
	exists, err := a.rowExists(&models.LLM{}, uint(id))
	if err != nil {
		performanceError(c, err)
		return performance.Filter{}, false
	}
	if !exists {
		simpleError(c, http.StatusNotFound, "Not Found", "LLM not found")
		return performance.Filter{}, false
	}
	f := performance.Filter{LLMIDs: []uint{uint(id)}}
	// An empty model is no filter (a cleared filter sends model=).
	if m := c.Query("model"); m != "" {
		f.Model = &m
	}
	return f, true
}

// readableLLM is an LLM the caller can read, for the performance lists.
type readableLLM struct {
	ID     uint   `json:"id"`
	Name   string `json:"name"`
	Vendor string `json:"vendor"`
}

// readableLLMs are the LLMs the caller can read (the llms list scopes), by
// id. It answers 400 and returns false on a bad workspace_id.
func (a *API) readableLLMs(c *gin.Context) (map[uint]readableLLM, []uint, bool) {
	scopes, ok := a.listWorkspaceScopes(c, "llms", "")
	if !ok {
		return nil, nil, false
	}
	var llms []readableLLM
	if err := a.service.DB.WithContext(c.Request.Context()).Model(&models.LLM{}).Scopes(scopes...).
		Select("id, name, vendor").Find(&llms).Error; err != nil {
		performanceError(c, err)
		return nil, nil, false
	}
	byID := make(map[uint]readableLLM, len(llms))
	ids := make([]uint, 0, len(llms))
	for _, l := range llms {
		byID[l.ID] = l
		ids = append(ids, l.ID)
	}
	return byID, ids, true
}

// getLLMPerformance godoc
// @Summary Get an LLM's performance summary
// @Description Headline latency metrics of an LLM (or one of its models) at a percentile, with sample counts, request counts and provider error, 429 and timeout rates, for a date range and the previous range of the same length (null without data). A percentile is null below the sample-size rule (PERFORMANCE_MIN_TAIL_SAMPLES ÷ (1 − p)). TTFT, first answer, provider TTFT and output speed count streaming requests only. The range is clamped to the rollup retention. Needs read on the LLM.
// @Tags performance
// @Produce json
// @Param id path int true "LLM ID"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Param model query string false "Only this model"
// @Success 200 {object} map[string]performance.Summary
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/performance [get]
// @Security BearerAuth
func (a *API) getLLMPerformance(c *gin.Context) {
	f, ok := a.performanceLLMFilter(c)
	if !ok {
		return
	}
	w, ok := a.performanceWindow(c)
	if !ok {
		return
	}
	s, err := a.performanceReader().Summary(c.Request.Context(), f, w)
	if err != nil {
		performanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": s})
}

// getLLMPerformanceSeries godoc
// @Summary Get an LLM's performance over time
// @Description One metric of an LLM (or one of its models) per hour (ranges of 2 days or less) or per UTC day: p50 and the selected percentile with the sample count, or, for error_rate, the share of attempts with a provider error. Periods without data are left out. Needs read on the LLM.
// @Tags performance
// @Produce json
// @Param id path int true "LLM ID"
// @Param metric query string true "ttft, first_answer, output_speed, end_to_end or error_rate"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Param model query string false "Only this model"
// @Success 200 {object} map[string]performance.Series
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/performance/series [get]
// @Security BearerAuth
func (a *API) getLLMPerformanceSeries(c *gin.Context) {
	f, ok := a.performanceLLMFilter(c)
	if !ok {
		return
	}
	w, ok := a.performanceWindow(c)
	if !ok {
		return
	}
	s, err := a.performanceReader().Series(c.Request.Context(), f, w, c.Query("metric"))
	if errors.Is(err, performance.ErrBadMetric) {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	if err != nil {
		performanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": s})
}

// getLLMPerformanceBreakdown godoc
// @Summary Get where an LLM's request time goes
// @Description End-to-end latency of an LLM (or one of its models) split into gateway segments (auth & plugins, request filters & guardrails, translate, response filter hold, other gateway time) and the provider: each segment's average (the averages add up to the average end-to-end of the requests with phase timings), its value at the percentile and its share, and the gateway overhead. Needs read on the LLM.
// @Tags performance
// @Produce json
// @Param id path int true "LLM ID"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Param model query string false "Only this model"
// @Success 200 {object} map[string]performance.Breakdown
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/performance/breakdown [get]
// @Security BearerAuth
func (a *API) getLLMPerformanceBreakdown(c *gin.Context) {
	f, ok := a.performanceLLMFilter(c)
	if !ok {
		return
	}
	w, ok := a.performanceWindow(c)
	if !ok {
		return
	}
	b, err := a.performanceReader().Breakdown(c.Request.Context(), f, w)
	if err != nil {
		performanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": b})
}

// getLLMPerformanceModels godoc
// @Summary Get an LLM's performance per model
// @Description Each model the LLM served in the range, most requests first: headline metrics at the percentile and request and error counts. Needs read on the LLM.
// @Tags performance
// @Produce json
// @Param id path int true "LLM ID"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/performance/models [get]
// @Security BearerAuth
func (a *API) getLLMPerformanceModels(c *gin.Context) {
	f, ok := a.performanceLLMFilter(c)
	if !ok {
		return
	}
	f.Model = nil
	w, ok := a.performanceWindow(c)
	if !ok {
		return
	}
	groups, err := a.performanceReader().ByModel(c.Request.Context(), f, w)
	if err != nil {
		performanceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"window": w, "models": groups}})
}

// llmPerformance is one LLM's row in the performance lists.
type llmPerformance struct {
	LLM readableLLM `json:"llm"`
	performance.Stats
}

// listLLMPerformance godoc
// @Summary List LLM performance
// @Description Every LLM the caller can read that had traffic in the range, most requests first: headline metrics at the percentile and request and error counts (the Dashboard's Model performance panel). Needs read on LLMs.
// @Tags performance
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /performance/llms [get]
// @Security BearerAuth
func (a *API) listLLMPerformance(c *gin.Context) {
	a.llmPerformanceList(c, nil)
}

// compareModelPerformance godoc
// @Summary Compare a model across providers
// @Description Each LLM the caller can read that served the model in the range, most requests first: provider TTFT (the comparable TTFT across providers), output speed, end-to-end latency, error rate and requests. metrics.response_filter_hold_average is the LLM's average response filter time in ms (null without phase timings): above 0, its response filters may have held streams, and provider TTFT and output speed, which leave a hold out whole, can read faster than the provider was. Needs read on LLMs.
// @Tags performance
// @Produce json
// @Param model query string true "Model name"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /performance/model-comparison [get]
// @Security BearerAuth
func (a *API) compareModelPerformance(c *gin.Context) {
	model := c.Query("model")
	if model == "" {
		simpleError(c, http.StatusBadRequest, "Bad Request", "model is required")
		return
	}
	a.llmPerformanceList(c, &model)
}

// llmPerformanceList answers the per-LLM stats of the readable LLMs, of
// model when set.
func (a *API) llmPerformanceList(c *gin.Context, model *string) {
	w, ok := a.performanceWindow(c)
	if !ok {
		return
	}
	llms, ids, ok := a.readableLLMs(c)
	if !ok {
		return
	}
	groups, err := a.performanceReader().ByLLM(c.Request.Context(), performance.Filter{LLMIDs: ids, Model: model}, w)
	if err != nil {
		performanceError(c, err)
		return
	}
	out := make([]llmPerformance, 0, len(groups))
	for _, g := range groups {
		out = append(out, llmPerformance{LLM: llms[g.LLMID], Stats: g.Stats})
	}
	data := gin.H{"window": w, "llms": out}
	if model != nil {
		data["model"] = *model
	}
	c.JSON(http.StatusOK, gin.H{"data": data})
}

// routerTarget is one target of a router in its performance view.
type routerTarget struct {
	LLM   readableLLM `json:"llm"`
	Model string      `json:"model"`
	// Pool and Weight are the target's configuration (its first pool);
	// empty and 0 for traffic to an LLM the router no longer lists.
	Pool   string `json:"pool"`
	Weight int    `json:"weight"`
	Active bool   `json:"active"`
	// Attempts, ProviderErrors, Share and ErrorRate are the router's own
	// traffic to the target.
	Attempts       int64    `json:"attempts"`
	ProviderErrors int64    `json:"provider_errors"`
	Share          *float64 `json:"share"`
	ErrorRate      *float64 `json:"error_rate"`
	// ProviderTTFT, EndToEnd and Requests are the target's (LLM and model)
	// over all its traffic: latency is the provider's, not the router's.
	ProviderTTFT performance.Value `json:"provider_ttft"`
	EndToEnd     performance.Value `json:"end_to_end"`
	Requests     int64             `json:"requests"`
}

// getModelRouterPerformance godoc
// @Summary Get a model router's target performance
// @Description For each target of the router (LLM and model): its pool weight, the router's attempts to it and their share of the router's traffic, its error rate through the router, and the target's provider TTFT, end-to-end latency and requests at the percentile. Configured targets without traffic are listed with 0 attempts. Needs read on the model router (Enterprise), and llms:read when the targets name LLMs.
// @Tags performance
// @Produce json
// @Param id path int true "Model router ID"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD, inclusive)"
// @Param percentile query int false "Percentile: 50, 90, 95 or 99 (default 95)"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse "Enterprise feature required"
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /model-routers/{id}/performance [get]
// @Security BearerAuth
func (a *API) getModelRouterPerformance(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "Invalid model router ID")
		return
	}
	router, err := a.service.ModelRouterService.GetRouter(uint(id))
	if err != nil || router == nil {
		a.respondModelRouterLookupError(c, uint(id), err)
		return
	}
	if !a.requireVisible(c, "model-routers", router.WorkspaceID, modelRouterNotFound) {
		return
	}
	// Targets name LLMs and carry their latency: like the router itself
	// (getModelRouter), that needs llms:read. Checked before the reads
	// when the pools name LLMs, and again for traffic-only targets.
	if !a.requireRouterLLMRead(c, len(router.Pools) > 0) {
		return
	}
	w, ok := a.performanceWindow(c)
	if !ok {
		return
	}
	targets, err := a.routerTargets(c, router, w)
	if err != nil {
		performanceError(c, err)
		return
	}
	if !a.requireRouterLLMRead(c, len(targets) > 0) {
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"window": w, "router_id": router.ID, "targets": targets}})
}

// routerTargets builds a router's targets: its traffic per LLM and model
// (performance_router_hours, by router id), joined with each configured
// pool vendor and with the target's latency (performance_rollup_hours).
func (a *API) routerTargets(c *gin.Context, router *models.ModelRouter, w performance.Window) ([]routerTarget, error) {
	ctx := c.Request.Context()
	reader := a.performanceReader()
	traffic, err := reader.RouterTraffic(ctx, "model_router", router.ID, w)
	if err != nil {
		return nil, err
	}
	type vendor struct {
		pool   string
		weight int
		active bool
	}
	vendors := map[uint]vendor{}
	var order []uint
	for _, p := range router.Pools {
		for _, v := range p.Vendors {
			if _, seen := vendors[v.LLMID]; !seen {
				vendors[v.LLMID] = vendor{pool: p.Name, weight: v.Weight, active: v.Active}
				order = append(order, v.LLMID)
			}
		}
	}
	ids := append([]uint(nil), order...)
	// Latency is read only for the LLMs with traffic (idle targets carry
	// none). Non-nil even when empty: a nil Filter.LLMIDs reads every LLM.
	trafficIDs := []uint{}
	var total int64
	withTraffic := map[uint]bool{}
	for _, t := range traffic {
		total += t.Attempts
		if !withTraffic[t.LLMID] {
			trafficIDs = append(trafficIDs, t.LLMID)
			if _, ok := vendors[t.LLMID]; !ok {
				ids = append(ids, t.LLMID)
			}
		}
		withTraffic[t.LLMID] = true
	}
	var llms []readableLLM
	if len(ids) > 0 {
		if err := a.service.DB.WithContext(ctx).Model(&models.LLM{}).Unscoped().Where("id IN ?", ids).
			Select("id, name, vendor").Find(&llms).Error; err != nil {
			return nil, err
		}
	}
	names := map[uint]readableLLM{}
	for _, l := range llms {
		names[l.ID] = l
	}
	groups, err := reader.ByModel(ctx, performance.Filter{LLMIDs: trafficIDs}, w)
	if err != nil {
		return nil, err
	}
	type target struct {
		llm   uint
		model string
	}
	latency := map[target]performance.Stats{}
	for _, g := range groups {
		latency[target{g.LLMID, g.Model}] = g.Stats
	}

	out := make([]routerTarget, 0, len(traffic)+len(order))
	for _, t := range traffic {
		v := vendors[t.LLMID]
		st := latency[target{t.LLMID, t.Model}]
		out = append(out, routerTarget{
			LLM: names[t.LLMID], Model: t.Model, Pool: v.pool, Weight: v.weight, Active: v.active,
			Attempts: t.Attempts, ProviderErrors: t.ProviderErrors,
			Share: performance.Rate(t.Attempts, total), ErrorRate: performance.Rate(t.ProviderErrors, t.Attempts),
			ProviderTTFT: st.Metrics.ProviderTTFT, EndToEnd: st.Metrics.EndToEnd, Requests: st.Requests,
		})
	}
	for _, id := range order {
		if withTraffic[id] {
			continue
		}
		v := vendors[id]
		out = append(out, routerTarget{LLM: names[id], Pool: v.pool, Weight: v.weight, Active: v.active})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Attempts > out[j].Attempts })
	return out, nil
}
