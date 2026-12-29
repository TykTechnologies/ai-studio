package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/gin-gonic/gin"
)

// getChatRecordsPerDay godoc
// @Summary Get chat records per day
// @Description Get the total number of chat records per day for a given time period
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/chat-records-per-day [get]
func (a *API) getChatRecordsPerDay(c *gin.Context) {
	var startDate, endDate *time.Time

	// Parse start_date if provided
	if startDateStr := c.Query("start_date"); startDateStr != "" {
		parsedDate, err := time.Parse("2006-01-02", startDateStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid start_date format"}},
			})
			return
		}
		startDate = &parsedDate
	}

	// Parse end_date if provided
	if endDateStr := c.Query("end_date"); endDateStr != "" {
		parsedDate, err := time.Parse("2006-01-02", endDateStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid end_date format"}},
			})
			return
		}
		// The end day is inclusive: the range ends (exclusively) at the next midnight
		endOfDay := nextMidnight(parsedDate)
		endDate = &endOfDay
	}

	chartData, err := analytics.GetChatRecordsPerDay(a.service.DB.WithContext(c.Request.Context()), startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get chat records per day"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getToolCallsPerDay godoc
// @Summary Get tool calls per day
// @Description Get the total number of tool calls per day for a given time period
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/tool-calls-per-day [get]
func (a *API) getToolCallsPerDay(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetToolCallsPerDay(a.service.DB.WithContext(c.Request.Context()), startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get tool calls per day"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getChatRecordsPerUser godoc
// @Summary Get chat records per user
// @Description Get the total number of chat records per user for a given time period
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/chat-records-per-user [get]
func (a *API) getChatRecordsPerUser(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetChatRecordsPerUser(a.service.DB.WithContext(c.Request.Context()), startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get chat records per user"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// parseDateParam reads a required YYYY-MM-DD query parameter. Returning
// time.Parse's error verbatim surfaced a raw Go format string to API callers
// (`parsing time "" as "2006-01-02": cannot parse "" as "2006"`), which says
// nothing about which parameter was wrong or what it wanted.
func parseDateParam(c *gin.Context, name string) (time.Time, error) {
	raw := c.Query(name)
	if raw == "" {
		return time.Time{}, fmt.Errorf("%s is required, in YYYY-MM-DD format", name)
	}

	value, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be in YYYY-MM-DD format, got %q", name, raw)
	}
	return value, nil
}

// getDateRange parses start_date and end_date (YYYY-MM-DD, end inclusive).
// The end it returns is exclusive, the midnight after end_date: callers
// query time_stamp >= start AND time_stamp < end.
func getDateRange(c *gin.Context) (time.Time, time.Time, error) {
	startDate, err := parseDateParam(c, "start_date")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}

	endDate, err := parseDateParam(c, "end_date")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}

	// end_date is inclusive: the range ends (exclusively) at the next
	// midnight, so a call at 23:59:59.5 still counts.
	endDate = nextMidnight(endDate)

	return startDate, endDate, nil
}

// nextMidnight is the start of the day after t's, the exclusive end of a
// range whose last day is t's.
func nextMidnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()).AddDate(0, 0, 1)
}

// Helper function to get interaction type from query parameters
func getInteractionType(c *gin.Context) *models.InteractionType {
	typeStr := c.Query("interaction_type")
	if typeStr == "" {
		return nil
	}

	interactionType := models.InteractionType(typeStr)
	if interactionType != models.ChatInteraction && interactionType != models.ProxyInteraction {
		return nil
	}
	return &interactionType
}

// getCostAnalysis godoc
// @Summary Get cost analysis
// @Description Get the total cost per day for a given time period
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/cost-analysis [get]
func (a *API) getCostAnalysis(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartDataMap, err := analytics.GetCostAnalysis(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, getInteractionType(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get cost analysis"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartDataMap)
}

// getMostUsedLLMModels godoc
// @Summary Get most used LLM models
// @Description Get the usage count for each LLM model
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/most-used-llm-models [get]
func (a *API) getMostUsedLLMModels(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetMostUsedLLMModels(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, getInteractionType(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get most used LLM models"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getToolUsageStatistics godoc
// @Summary Get tool usage statistics
// @Description Get the usage count for each tool
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/tool-usage-statistics [get]
func (a *API) getToolUsageStatistics(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetToolUsageStatistics(a.service.DB.WithContext(c.Request.Context()), startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get tool usage statistics"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getToolOperationsUsageOverTime godoc
// @Summary Get tool operations usage over time for a specific tool
// @Description Get the usage count for each operation of a specific tool over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param tool_id query string true "Tool ID"
// @Success 200 {object} models.MultiAxisChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/tool-operations-usage-over-time [get]
func (a *API) getToolOperationsUsageOverTime(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	toolIDStr := c.Query("tool_id")
	if toolIDStr == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "tool_id parameter is required"}},
		})
		return
	}

	toolID, err := strconv.ParseUint(toolIDStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool_id parameter"}},
		})
		return
	}

	chartData, err := analytics.GetToolOperationsUsageOverTime(a.service.DB.WithContext(c.Request.Context()), uint(toolID), startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get tool operations usage over time"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getUniqueUsersPerDay godoc
// @Summary Get unique users per day
// @Description Get the number of unique users per day
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/unique-users-per-day [get]
func (a *API) getUniqueUsersPerDay(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetUniqueUsersPerDay(a.service.DB.WithContext(c.Request.Context()), startDate, endDate)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get unique users per day"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getTokenUsagePerUser godoc
// @Summary Get token usage per user
// @Description Get the total token usage for each user
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/token-usage-per-user [get]
func (a *API) getTokenUsagePerUser(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetTokenUsagePerUser(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, getInteractionType(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get token usage per user"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getTokenUsagePerApp godoc
// @Summary Get token usage per app
// @Description Get the total token usage for each app
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/token-usage-per-app [get]
func (a *API) getTokenUsagePerApp(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chartData, err := analytics.GetTokenUsagePerApp(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, getInteractionType(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get token usage per app"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getTokenUsageForApp godoc
// @Summary Get token usage for a specific app
// @Description Get the token usage for a specific app over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param app_id query int true "App ID"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/token-usage-for-app [get]
func (a *API) getTokenUsageForApp(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	appID, err := strconv.ParseUint(c.Query("app_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid app_id"}},
		})
		return
	}

	chartData, err := analytics.GetTokenUsageForApp(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, uint(appID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get token usage for app"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getChatInteractionsForChat godoc
// @Summary Get chat interactions for a specific chat
// @Description Get the number of interactions for a specific chat over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param chat_id query string true "Chat ID"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/chat-interactions-for-chat [get]
func (a *API) getChatInteractionsForChat(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	chatID := c.Query("chat_id")
	if chatID == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Missing chat_id"}},
		})
		return
	}

	chartData, err := analytics.GetChatInteractionsForChat(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, chatID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get chat interactions for chat"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getModelUsage godoc
// @Summary Get usage statistics for a specific model
// @Description Get the usage statistics for a specific model over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param model_name query string true "Model Name"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/model-usage [get]
func (a *API) getModelUsage(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	modelName := c.Query("model_name")
	if modelName == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Missing model_name"}},
		})
		return
	}

	chartData, err := analytics.GetModelUsage(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, modelName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get model usage"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getVendorUsage godoc
// @Summary Get usage statistics for a specific vendor
// @Description Get the usage statistics for a specific vendor over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param vendor query string true "Vendor Name"
// @Param llm_id query int false "LLM ID to filter by"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/vendor-usage [get]
func (a *API) getVendorUsage(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	vendor := c.Query("vendor")
	if vendor == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Missing vendor"}},
		})
		return
	}

	var llmID *uint
	if llmIDStr := c.Query("llm_id"); llmIDStr != "" {
		id, err := strconv.ParseUint(llmIDStr, 10, 32)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid llm_id"}},
			})
			return
		}
		u := uint(id)
		llmID = &u
	}

	chartData, err := analytics.GetVendorUsage(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, vendor, llmID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get vendor usage"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getUsage godoc
// @Summary Get token usage and cost data with flexible filtering
// @Description Get token usage and cost data filtered by vendor, LLM ID, app ID, and interaction type
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param vendor query string false "Vendor name to filter by"
// @Param llm_id query int false "LLM ID to filter by"
// @Param app_id query int false "App ID to filter by"
// @Param interaction_type query string false "Interaction type to filter by (chat/proxy)"
// @Param model_name query string false "Model name to filter by (as recorded in usage records)"
// @Success 200 {object} models.MultiAxisChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/usage [get]
func (a *API) getUsage(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	var llmID *uint
	if llmIDStr := c.Query("llm_id"); llmIDStr != "" {
		id, err := strconv.ParseUint(llmIDStr, 10, 32)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid llm_id"}},
			})
			return
		}
		u := uint(id)
		llmID = &u
	}

	var appID *uint
	if appIDStr := c.Query("app_id"); appIDStr != "" {
		id, err := strconv.ParseUint(appIDStr, 10, 32)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid app_id"}},
			})
			return
		}
		u := uint(id)
		appID = &u
	}

	vendor := c.Query("vendor")
	interactionType := getInteractionType(c)
	modelName := c.Query("model_name")

	chartData, err := analytics.GetUsage(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, vendor, llmID, appID, interactionType, modelName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get usage data"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getTokenUsageAndCostForApp godoc
// @Summary Get token usage and cost for a specific app
// @Description Get the token usage and total cost for a specific app over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param app_id query int true "App ID"
// @Success 200 {object} models.MultiAxisChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/token-usage-and-cost-for-app [get]
func (a *API) getTokenUsageAndCostForApp(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	appID, err := strconv.ParseUint(c.Query("app_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid app_id"}},
		})
		return
	}

	chartData, err := analytics.GetTokenUsageAndCostForApp(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, uint(appID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get token usage and cost for app"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getTotalCostPerVendorAndModel godoc
// @Summary Get total cost per vendor and model
// @Description Get the total cost per vendor and model for a given time period, including currency
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
//
// @Success 200 {array} models.VendorModelCost
//
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/total-cost-per-vendor-and-model [get]
func (a *API) getTotalCostPerVendorAndModel(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	var llmID *uint
	if llmIDStr := c.Query("llm_id"); llmIDStr != "" {
		id, err := strconv.ParseUint(llmIDStr, 10, 32)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid llm_id"}},
			})
			return
		}
		u := uint(id)
		llmID = &u
	}

	costs, err := analytics.GetTotalCostPerVendorAndModel(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, getInteractionType(c), llmID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get total cost per vendor and model"}},
		})
		return
	}

	c.JSON(http.StatusOK, costs)
}

// getAppsForModel godoc
// @Summary Get the apps that used a model
// @Description List every app that called the given model through the given LLM entry in the period, with request counts, cost and first/last use. Most recently used first.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param llm_id query int true "LLM ID"
// @Param model_name query string true "Model name as recorded in usage records"
// @Param interaction_type query string false "Interaction type to filter by (chat/proxy)"
// @Success 200 {array} analytics.ModelAppUsage
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/apps-for-model [get]
func (a *API) getAppsForModel(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	llmIDStr := c.Query("llm_id")
	if llmIDStr == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Missing llm_id"}},
		})
		return
	}
	llmID, err := strconv.ParseUint(llmIDStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid llm_id"}},
		})
		return
	}

	modelName := c.Query("model_name")
	if modelName == "" {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Missing model_name"}},
		})
		return
	}

	apps, err := analytics.GetAppsForModel(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, uint(llmID), modelName, getInteractionType(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get apps for model"}},
		})
		return
	}

	c.JSON(http.StatusOK, apps)
}

// getProxyLogsForLLM godoc
// @Summary Get proxy logs for a specific LLM
// @Description Get paginated proxy logs for a specific LLM, each with the end-to-end latency (latency_ms) and time to first token (ttft_ms) of its chat record, joined by request id and LLM. An attempt without a chat record (a failed failover rung, a refusal) has neither. sort=latency lists the slowest first, attempts without a latency last.
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param llm_id query int true "LLM ID"
// @Param page query int false "Page number (default: 1)"
// @Param page_size query int false "Page size (default: 10)"
// @Param search query string false "Search term (searches request and response bodies)"
// @Param sort query string false "time (newest first, default) or latency (slowest first)"
// @Param agent_type_id query string false "Only this agent type of the catalog"
// @Param agent_type_source query string false "Only agent types from this source: registry, token, declared or detected"
// @Param session_id query string false "Only the session with this id of the harness"
// @Param agent_version_flagged query bool false "Only calls from an agent version the catalog does not accept. A call has the version flag and the policy checksum if usage was recorded for it. Most refused and failed calls have a record with zero usage. Requests that only count tokens, refused or failed calls to OpenAI's Responses API, failed streaming calls in Bedrock's own API format, and failed calls whose answer cannot be read have neither, and this filter does not find them"
// @Param agent_type_mismatch query bool false "Only calls whose agent type their project does not expect (unexpected), or that have none while the project expects some (unknown). Limited to calls with recorded usage like agent_version_flagged. A call refused because of its agent type has none"
// @Success 200 {object} models.PaginatedProxyLogs
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/proxy-logs-for-llm [get]
func (a *API) getProxyLogsForLLM(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	llmID, err := strconv.ParseUint(c.Query("llm_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid llm_id"}},
		})
		return
	}

	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}

	pageSize, err := strconv.Atoi(c.DefaultQuery("page_size", "10"))
	if err != nil || pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}

	search := c.Query("search")
	sort := c.Query("sort")
	if !analytics.ValidProxyLogSort(sort) {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "sort must be time or latency"}},
		})
		return
	}

	filter, ok := proxyLogFilterQuery(c)
	if !ok {
		return
	}

	logs, totalCount, err := analytics.GetProxyLogsWithLatencyForLLM(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, uint(llmID), page, pageSize, search, sort, filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get proxy logs for LLM"}},
		})
		return
	}

	totalPages := (totalCount + int64(pageSize) - 1) / int64(pageSize)

	response := models.PaginatedProxyLogs{
		Data: make([]models.ProxyLogResponse, len(logs)),
		Meta: struct {
			TotalCount int64 `json:"total_count"`
			TotalPages int   `json:"total_pages"`
			PageSize   int   `json:"page_size"`
			PageNumber int   `json:"page_number"`
		}{
			TotalCount: totalCount,
			TotalPages: int(totalPages),
			PageSize:   pageSize,
			PageNumber: page,
		},
	}

	for i, log := range logs {
		response.Data[i] = newProxyLogResponse(log)
		response.Data[i].Attributes.LatencyMS = log.LatencyMS
		response.Data[i].Attributes.TTFTMS = log.TTFTMS
	}

	c.JSON(http.StatusOK, response)
}

// newProxyLogResponse is a proxy log with its chat record's coding agent
// fields.
func newProxyLogResponse(log analytics.ProxyLogLatency) models.ProxyLogResponse {
	r := models.NewProxyLogResponse(log.ProxyLog)
	r.Attributes.AgentVersionFlag, r.Attributes.AgentTypeMismatch = log.AgentVersionFlag, log.AgentTypeMismatch
	if r.Attributes.Identity != nil {
		r.Attributes.Identity.ManagedPolicyChecksum = log.ManagedPolicyChecksum
	}
	return r
}

// getProxyLogsForApp godoc
// @Summary Get proxy logs for a specific app
// @Description Get paginated proxy logs for a specific app
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param app_id query int true "App ID"
// @Param page query int false "Page number (default: 1)"
// @Param page_size query int false "Page size (default: 10)"
// @Param search query string false "Search term for request/response body"
// @Param agent_type_id query string false "Only this agent type of the catalog"
// @Param agent_type_source query string false "Only agent types from this source: registry, token, declared or detected"
// @Param session_id query string false "Only the session with this id of the harness"
// @Param agent_version_flagged query bool false "Only calls from an agent version the catalog does not accept. A call has the version flag and the policy checksum if usage was recorded for it. Most refused and failed calls have a record with zero usage. Requests that only count tokens, refused or failed calls to OpenAI's Responses API, failed streaming calls in Bedrock's own API format, and failed calls whose answer cannot be read have neither, and this filter does not find them"
// @Param agent_type_mismatch query bool false "Only calls whose agent type their project does not expect (unexpected), or that have none while the project expects some (unknown). Limited to calls with recorded usage like agent_version_flagged. A call refused because of its agent type has none"
// @Success 200 {object} models.PaginatedProxyLogs
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/proxy-logs-for-app [get]
func (a *API) getProxyLogsForApp(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	appID, err := strconv.ParseUint(c.Query("app_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid app_id"}},
		})
		return
	}

	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 {
		page = 1
	}

	pageSize, err := strconv.Atoi(c.DefaultQuery("page_size", "10"))
	if err != nil || pageSize < 1 || pageSize > 100 {
		pageSize = 10
	}

	search := c.Query("search")

	filter, ok := proxyLogFilterQuery(c)
	if !ok {
		return
	}

	logs, totalCount, err := analytics.GetProxyLogsWithLatencyForApp(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, uint(appID), page, pageSize, search, filter)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get proxy logs for app"}},
		})
		return
	}

	totalPages := (totalCount + int64(pageSize) - 1) / int64(pageSize)

	response := models.PaginatedProxyLogs{
		Data: make([]models.ProxyLogResponse, len(logs)),
		Meta: struct {
			TotalCount int64 `json:"total_count"`
			TotalPages int   `json:"total_pages"`
			PageSize   int   `json:"page_size"`
			PageNumber int   `json:"page_number"`
		}{
			TotalCount: totalCount,
			TotalPages: int(totalPages),
			PageSize:   pageSize,
			PageNumber: page,
		},
	}

	for i, log := range logs {
		response.Data[i] = newProxyLogResponse(log)
	}

	c.JSON(http.StatusOK, response)
}

// getBudgetUsage godoc
// @Summary Get current monthly budget usage for apps and LLMs
// @Description Returns usage of monthly budgets for apps and LLMs, with optional date range for total cost
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string false "Start date (YYYY-MM-DD) for total cost calculation"
// @Param end_date query string false "End date (YYYY-MM-DD) for total cost calculation"
// @Success 200 {array} models.BudgetUsage
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/budget-usage [get]
func (a *API) getBudgetUsage(c *gin.Context) {
	var startDate, endDate time.Time
	var err error

	// Parse start_date if provided
	if startDateStr := c.Query("start_date"); startDateStr != "" {
		startDate, err = time.Parse("2006-01-02", startDateStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid start_date format"}},
			})
			return
		}
	}

	// Parse end_date if provided
	if endDateStr := c.Query("end_date"); endDateStr != "" {
		endDate, err = time.Parse("2006-01-02", endDateStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid end_date format"}},
			})
			return
		}
	}

	// Parse llm_id if provided
	var llmID *uint
	if llmIDStr := c.Query("llm_id"); llmIDStr != "" {
		id, err := strconv.ParseUint(llmIDStr, 10, 32)
		if err != nil {
			c.JSON(http.StatusBadRequest, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Invalid llm_id"}},
			})
			return
		}
		u := uint(id)
		llmID = &u
	}

	usageList, err := analytics.GetBudgetUsage(a.service.DB.WithContext(c.Request.Context()), &startDate, &endDate, llmID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to retrieve budget usage"}},
		})
		return
	}

	response := make([]map[string]interface{}, len(usageList))
	for i, u := range usageList {
		response[i] = map[string]interface{}{
			"name":            u.Name,
			"entity_type":     u.EntityType,
			"budget":          u.Budget,
			"spent":           u.Spent,
			"usage":           u.Usage,
			"budgetStartDate": u.BudgetStartDate,
			"totalCost":       u.TotalCost,
			"entity_id":       u.EntityID,
			"total_tokens":    u.TotalTokens,
			"user_id":         u.UserID,
			"user_email":      u.UserEmail,
			// "spent" is in "currency"; a period that mixes currencies has
			// its spend by currency here instead (and is refused).
			"period_start":         u.PeriodStart,
			"period_end":           u.PeriodEnd, // the next period's start
			"currency":             u.Currency,
			"mixed_currency_spend": u.MixedCurrencySpend,
		}
	}

	c.JSON(http.StatusOK, response)
}

// getBudgetUsageForApp godoc
// @Summary Get budget usage for a specific app
// @Description Get the current budget usage for a specific app
// @Tags Analytics
// @Accept json
// @Produce json
// @Param app_id query int true "App ID"
//
// @Success 200 {object} models.AppBudgetUsageResponse
//
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/budget-usage-for-app [get]
func (a *API) getBudgetUsageForApp(c *gin.Context) {
	appID, err := strconv.ParseUint(c.Query("app_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid app_id"}},
		})
		return
	}

	app, err := a.service.GetAppByID(uint(appID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get app"}},
		})
		return
	}

	// The portal route (/analytics/budget-usage-for-app) is open to every
	// signed-in user, so a caller may only read their own apps unless they
	// hold analytics read (the admin route's permission, which resolves to
	// the wildcard for administrators). No identifiable caller is a refusal,
	// not a pass, so a misconfigured middleware chain cannot open the data.
	caller, _ := c.Get("user")
	u, ok := caller.(*models.User)
	if !ok || u == nil {
		c.JSON(http.StatusUnauthorized, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Unauthorized", Detail: "User not found in context"}},
		})
		return
	}
	if !app.OwnedBy(u.ID) && !authz.Can(c, authz.Read("analytics")) {
		c.JSON(http.StatusForbidden, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Forbidden", Detail: "You don't have permission to access this app's budget"}},
		})
		return
	}

	// The current budget period, as enforcement counts it (not everything
	// since the budget start date).
	now := time.Now()
	start, next := budget.Period(budget.PeriodKind(app.BudgetPeriod), app.BudgetStartDate, now)

	spent, err := a.service.Budget.GetMonthlySpending(uint(appID), start, now)
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get monthly spending"}},
		})
		return
	}

	// A budget's currency is implied by its spend: the one currency of
	// current_usage, or, when the period mixes currencies (which the budget
	// refuses), the spend by currency and a current_usage of 0. Spend is
	// tracked in Enterprise only.
	var currency string
	var mixed map[string]float64
	if budget.IsEnterpriseAvailable() {
		byCurrency, err := analytics.GetAppSpending(a.service.DB.WithContext(c.Request.Context()), []analytics.AppSpendWindow{{AppID: uint(appID), Start: start}}, now)
		if err != nil {
			c.JSON(http.StatusInternalServerError, models.ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Internal Server Error", Detail: "Failed to get monthly spending"}},
			})
			return
		}
		if currency, _, mixed = budget.SplitCurrency(byCurrency[uint(appID)]); mixed != nil {
			spent = 0
		}
	}

	var percentage *float64
	if app.MonthlyBudget != nil && *app.MonthlyBudget > 0 {
		p := (spent / *app.MonthlyBudget) * 100
		percentage = &p
	}

	response := struct {
		CurrentUsage       float64            `json:"current_usage"`
		MonthlyBudget      *float64           `json:"monthly_budget"`
		BudgetPeriod       string             `json:"budget_period"` // stored value; "" is monthly
		Percentage         *float64           `json:"percentage"`
		StartDate          time.Time          `json:"start_date"`
		PeriodEnd          time.Time          `json:"period_end"` // the next period's start
		Currency           string             `json:"currency,omitempty"`
		MixedCurrencySpend map[string]float64 `json:"mixed_currency_spend,omitempty"`
	}{
		CurrentUsage:       spent,
		MonthlyBudget:      app.MonthlyBudget,
		BudgetPeriod:       app.BudgetPeriod,
		Percentage:         percentage,
		StartDate:          start,
		PeriodEnd:          next,
		Currency:           currency,
		MixedCurrencySpend: mixed,
	}

	c.JSON(http.StatusOK, response)
}

// getAppInteractionsOverTime godoc
// @Summary Get app interactions over time
// @Description Get the number of LLM interactions for a specific app over time
// @Tags Analytics
// @Accept json
// @Produce json
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Param app_id query int true "App ID"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} models.ErrorResponse
// @Failure 500 {object} models.ErrorResponse
// @Router /analytics/app-interactions-over-time [get]
func (a *API) getAppInteractionsOverTime(c *gin.Context) {
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	appID, err := strconv.ParseUint(c.Query("app_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid app_id"}},
		})
		return
	}

	chartData, err := analytics.GetAppInteractionsOverTime(a.service.DB.WithContext(c.Request.Context()), startDate, endDate, uint(appID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, models.ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to get app interactions over time"}},
		})
		return
	}

	c.JSON(http.StatusOK, chartData)
}
