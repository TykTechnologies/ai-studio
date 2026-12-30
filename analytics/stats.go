package analytics

import (
	"cmp"
	"database/sql/driver"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ScanTime is a time.Time that can be scanned from an aggregated datetime
// column such as MAX(time_stamp). An aggregate result column has no declared
// type, so the SQLite driver hands back the raw TEXT instead of a time.Time
// (Postgres keeps the timestamp type). Scanning such a column straight into a
// time.Time fails on SQLite with "unsupported Scan, storing driver.Value type
// string into type *time.Time"; this type accepts all three representations.
type ScanTime struct {
	time.Time
}

var scanTimeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

// Scan implements sql.Scanner.
func (s *ScanTime) Scan(value interface{}) error {
	switch v := value.(type) {
	case nil:
		s.Time = time.Time{}
		return nil
	case time.Time:
		s.Time = v
		return nil
	case string:
		return s.parse(v)
	case []byte:
		return s.parse(string(v))
	}
	return fmt.Errorf("ScanTime: unsupported scan type %T", value)
}

func (s *ScanTime) parse(raw string) error {
	if raw == "" {
		s.Time = time.Time{}
		return nil
	}
	for _, layout := range scanTimeLayouts {
		if t, err := time.Parse(layout, raw); err == nil {
			s.Time = t
			return nil
		}
	}
	return fmt.Errorf("ScanTime: cannot parse %q as a time", raw)
}

// Value implements driver.Valuer so GORM treats the type as a plain column.
func (s ScanTime) Value() (driver.Value, error) {
	return s.Time, nil
}

type ChartData struct {
	Labels []string  `json:"labels"`
	Data   []float64 `json:"data"`
	Cost   []float64 `json:"cost,omitempty"`
}

// Custom struct for scanning budget stats
type budgetStats struct {
	LLMID           uint
	Name            string
	MonthlyUsage    float64
	PeriodStart     *time.Time         `gorm:"-"` // set by periodUsage
	PeriodEnd       *time.Time         `gorm:"-"` // set by periodUsage
	Currency        string             `gorm:"-"` // set by periodUsage
	MixedCurrency   map[string]float64 `gorm:"-"` // set by periodUsage
	TotalCost       float64
	TotalTokens     int64
	MonthlyBudget   *float64
	BudgetStartDate string // Store as string and convert in toBudgetUsage
	UserID          uint
	UserEmail       string
}

// Convert string to *time.Time, handling empty strings and invalid formats
func parseDateTime(dateStr string) *time.Time {
	if dateStr == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02 15:04:05", dateStr)
	if err != nil {
		return nil
	}
	return &t
}

// Convert budgetStats to models.BudgetUsage
func (bs budgetStats) toBudgetUsage(entityType string) models.BudgetUsage {
	usage := float64(0)
	if bs.MonthlyBudget != nil && *bs.MonthlyBudget > 0 {
		usage = (bs.MonthlyUsage / *bs.MonthlyBudget) * 100
	}

	budgetStartDate := parseDateTime(bs.BudgetStartDate)

	var userEmail *string
	if bs.UserEmail != "" {
		userEmail = &bs.UserEmail
	}

	return models.BudgetUsage{
		EntityID:        bs.LLMID,
		Name:            bs.Name,
		EntityType:      entityType,
		Budget:          bs.MonthlyBudget,
		Spent:           bs.MonthlyUsage,
		Usage:           usage,
		TotalCost:       bs.TotalCost,
		TotalTokens:     bs.TotalTokens,
		BudgetStartDate: budgetStartDate,
		UserID:          bs.UserID,
		UserEmail:       userEmail,

		PeriodStart:        bs.PeriodStart,
		PeriodEnd:          bs.PeriodEnd,
		Currency:           bs.Currency,
		MixedCurrencySpend: bs.MixedCurrency,
	}
}

// GetChatRecordsPerDay returns the total number of chat records per day for a given time period
func GetChatRecordsPerDay(db *gorm.DB, startDate, endDate *time.Time) (*ChartData, error) {
	if startDate == nil || endDate == nil {
		return &ChartData{Labels: []string{}, Data: []float64{}}, nil
	}
	src, err := readUsage(db, *startDate, *endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date  string
		Count int64
	}

	err = src.Query.
		Select(models.UTCDaySQL(db)+" as date, "+src.Requests()+" as count").
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Data[i] = float64(result.Count)
	}

	return chartData, nil
}

func GetToolCallsPerDay(db *gorm.DB, startDate, endDate time.Time) (*ChartData, error) {
	var results []struct {
		Date  string
		Count int64
	}

	err := db.Model(&models.ToolCallRecord{}).
		Select(models.UTCDaySQL(db)+" as date, COUNT(*) as count").
		Where("time_stamp >= ? AND time_stamp < ?", startDate, endDate).
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Data[i] = float64(result.Count)
	}

	return chartData, nil
}

// GetChatRecordsPerUser returns the total number of chat records per user for a given time period
func GetChatRecordsPerUser(db *gorm.DB, startDate, endDate time.Time) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		UserID uint
		Count  int64
	}

	err = src.Query.
		Select("user_id, "+src.Requests()+" as count").
		Group("user_id").
		Order("count DESC, user_id").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = getUserName(db, result.UserID)
		chartData.Data[i] = float64(result.Count)
	}

	return chartData, nil
}

// modelNameSQL is a model as the charts name it.
const modelNameSQL = "COALESCE(NULLIF(name, ''), 'Unknown')"

// Helper function to get user name
func getUserName(db *gorm.DB, userID uint) string {
	strUserID := strconv.Itoa(int(userID))
	return "User " + strUserID
}

// GetCostAnalysis returns the total cost per day for each currency and interaction type
func GetCostAnalysis(db *gorm.DB, startDate, endDate time.Time, interactionType *models.InteractionType) (map[string]*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date     string
		Currency string
		Cost     float64
	}

	query := src.Query.
		Select(models.UTCDaySQL(db)+" as date, currency, SUM(cost) as cost")

	if interactionType != nil {
		query = query.Where("interaction_type = ?", *interactionType)
	}

	err = query.Group(models.UTCDaySQL(db)+", currency").
		Order("date, currency").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartDataMap := make(map[string]*ChartData)

	for _, result := range results {
		if _, exists := chartDataMap[result.Currency]; !exists {
			chartDataMap[result.Currency] = &ChartData{
				Labels: []string{},
				Data:   []float64{},
			}
		}
		chartDataMap[result.Currency].Labels = append(chartDataMap[result.Currency].Labels, result.Date)
		chartDataMap[result.Currency].Data = append(chartDataMap[result.Currency].Data, result.Cost/10000)
	}

	return chartDataMap, nil
}

// GetMostUsedLLMModels returns the usage count for each LLM model
func GetMostUsedLLMModels(db *gorm.DB, startDate, endDate time.Time, interactionType *models.InteractionType) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Name  string
		Count int64
	}

	query := src.Query.
		Select(modelNameSQL+" as name, "+src.Requests()+" as count")

	if interactionType != nil {
		query = query.Where("interaction_type = ?", *interactionType)
	}

	err = query.Group(modelNameSQL).
		Order("count DESC, "+modelNameSQL).
		Limit(10).
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Name
		chartData.Data[i] = float64(result.Count)
	}

	return chartData, nil
}

// GetToolUsageStatistics returns the usage count for each tool
func GetToolUsageStatistics(db *gorm.DB, startDate, endDate time.Time) (*ChartData, error) {
	var results []struct {
		Name  string
		Count int64
	}

	err := db.Model(&models.ToolCallRecord{}).
		Select("name, COUNT(*) as count").
		Where("time_stamp >= ? AND time_stamp < ?", startDate, endDate).
		Group("name").
		Order("count DESC").
		Limit(10).
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Name
		chartData.Data[i] = float64(result.Count)
	}

	return chartData, nil
}

// GetToolOperationsUsageOverTime returns the usage count for each operation of a specific tool over time
func GetToolOperationsUsageOverTime(db *gorm.DB, toolID uint, startDate, endDate time.Time) (*models.MultiAxisChartData, error) {
	// Get all operations for this tool with their usage over time
	var results []struct {
		Date  string
		Name  string
		Count int64
	}

	err := db.Model(&models.ToolCallRecord{}).
		Select(models.UTCDaySQL(db)+" as date, name, COUNT(*) as count").
		Where("tool_id = ? AND time_stamp >= ? AND time_stamp < ?", toolID, startDate, endDate).
		Group(models.UTCDaySQL(db)+", name").
		Order("date ASC, name ASC").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	// Build unique date labels and operation names
	dateSet := make(map[string]bool)
	operationSet := make(map[string]bool)

	for _, result := range results {
		dateSet[result.Date] = true
		operationSet[result.Name] = true
	}

	// Convert to sorted slices
	var dates []string
	for date := range dateSet {
		dates = append(dates, date)
	}
	sort.Strings(dates)

	var operations []string
	for op := range operationSet {
		operations = append(operations, op)
	}
	sort.Strings(operations)

	// Create a map for quick lookup
	dataMap := make(map[string]map[string]int64)
	for _, result := range results {
		if dataMap[result.Date] == nil {
			dataMap[result.Date] = make(map[string]int64)
		}
		dataMap[result.Date][result.Name] = result.Count
	}

	// Build datasets for each operation
	var datasets []models.Dataset
	for _, operation := range operations {
		data := make([]float64, len(dates))
		for i, date := range dates {
			if count, exists := dataMap[date][operation]; exists {
				data[i] = float64(count)
			} else {
				data[i] = 0
			}
		}

		datasets = append(datasets, models.Dataset{
			Label: operation,
			Data:  data,
			Yaxis: "y",
		})
	}

	chartData := &models.MultiAxisChartData{
		Labels:   dates,
		Datasets: datasets,
	}

	return chartData, nil
}

// GetUniqueUsersPerDay returns the number of unique users per day
func GetUniqueUsersPerDay(db *gorm.DB, startDate, endDate time.Time) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date  string
		Count int64
	}

	err = src.Query.
		Select(models.UTCDaySQL(db)+" as date, COUNT(DISTINCT user_id) as count").
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Data[i] = float64(result.Count)
	}

	return chartData, nil
}

// GetTokenUsagePerUser returns the total token usage for each user
func GetTokenUsagePerUser(db *gorm.DB, startDate, endDate time.Time, interactionType *models.InteractionType) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		UserID uint
		Tokens int64
	}

	query := src.Query.
		Select("user_id, SUM(total_tokens) as tokens")

	if interactionType != nil {
		query = query.Where("interaction_type = ?", *interactionType)
	}

	err = query.Group("user_id").
		Order("tokens DESC, user_id").
		Limit(10).
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = getUserName(db, result.UserID)
		chartData.Data[i] = float64(result.Tokens)
	}

	return chartData, nil
}

// GetTokenUsagePerApp returns the total token usage for each app
func GetTokenUsagePerApp(db *gorm.DB, startDate, endDate time.Time, interactionType *models.InteractionType) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		AppID  uint
		Tokens int64
	}

	query := src.Query.
		Select("app_id, SUM(total_tokens) as tokens")

	if interactionType != nil {
		query = query.Where("interaction_type = ?", *interactionType)
	}

	err = query.Group("app_id").
		Order("tokens DESC, app_id").
		Limit(10).
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = getAppName(db, result.AppID)
		chartData.Data[i] = float64(result.Tokens)
	}

	return chartData, nil
}

// Helper function to get app name
func getAppName(db *gorm.DB, appID uint) string {
	return "App " + strconv.Itoa(int(appID))
}

// GetTokenUsageForApp returns the token usage for a specific app over time
func GetTokenUsageForApp(db *gorm.DB, startDate, endDate time.Time, appID uint) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date   string
		Tokens int64
		Cost   float64
	}

	err = src.Query.
		Select(models.UTCDaySQL(db)+" as date, SUM(total_tokens) as tokens, SUM(cost) as cost").
		Where("app_id = ?", appID).
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	tokenData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	costData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		tokenData.Labels[i] = result.Date
		tokenData.Data[i] = float64(result.Tokens)
		costData.Labels[i] = result.Date
		costData.Data[i] = result.Cost / 10000
	}

	return &ChartData{
		Labels: tokenData.Labels,
		Data:   tokenData.Data,
		Cost:   costData.Data,
	}, nil
}

// GetChatInteractionsForChat returns the number of interactions for a specific chat over time
func GetChatInteractionsForChat(db *gorm.DB, startDate, endDate time.Time, chatID string) (*ChartData, error) {
	var results []struct {
		Date         string
		Interactions int64
	}

	err := db.Model(&models.LLMChatRecord{}).
		Select(models.UTCDaySQL(db)+" as date, COUNT(*) as interactions").
		Where("time_stamp >= ? AND time_stamp < ? AND chat_id = ?", startDate, endDate, chatID).
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Data[i] = float64(result.Interactions)
	}

	return chartData, nil
}

// GetAppInteractionsOverTime returns the number of LLM interactions for a specific app over time
func GetAppInteractionsOverTime(db *gorm.DB, startDate, endDate time.Time, appID uint) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date         string
		Interactions int64
	}

	err = src.Query.
		Select(models.UTCDaySQL(db)+" as date, "+src.Requests()+" as interactions").
		Where("app_id = ?", appID).
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &ChartData{
		Labels: make([]string, len(results)),
		Data:   make([]float64, len(results)),
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Data[i] = float64(result.Interactions)
	}

	return chartData, nil
}

// GetModelUsage returns the usage statistics for a specific model over time
func GetModelUsage(db *gorm.DB, startDate, endDate time.Time, modelName string) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date   string
		Tokens int64
		Cost   float64
		Calls  int64
	}

	err = src.Query.
		Select(models.UTCDaySQL(db)+" as date, SUM(total_tokens) as tokens, SUM(cost) as cost, "+src.Requests()+" as calls").
		Where("name = ?", modelName).
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	response := struct {
		Labels     []string  `json:"labels"`
		TokenUsage []float64 `json:"token_usage"`
		Cost       []float64 `json:"cost"`
	}{
		Labels:     make([]string, len(results)),
		TokenUsage: make([]float64, len(results)),
		Cost:       make([]float64, len(results)),
	}

	for i, result := range results {
		response.Labels[i] = result.Date
		response.TokenUsage[i] = float64(result.Tokens)
		response.Cost[i] = result.Cost / 10000
	}

	return &ChartData{
		Labels: response.Labels,
		Data:   response.TokenUsage,
		Cost:   response.Cost,
	}, nil
}

// GetVendorUsage returns the usage statistics for a specific vendor over time
func GetVendorUsage(db *gorm.DB, startDate, endDate time.Time, vendor string, llmID *uint) (*ChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date   string
		Tokens int64
		Cost   float64
		Calls  int64
	}

	query := src.Query.
		Select(models.UTCDaySQL(db)+" as date, SUM(total_tokens) as tokens, SUM(cost) as cost, "+src.Requests()+" as calls").
		Where("vendor = ?", vendor)

	if llmID != nil {
		query = query.Where("llm_id = ?", *llmID)
	}

	err = query.Debug().Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	response := struct {
		Labels     []string  `json:"labels"`
		TokenUsage []float64 `json:"token_usage"`
		Cost       []float64 `json:"cost"`
	}{
		Labels:     make([]string, len(results)),
		TokenUsage: make([]float64, len(results)),
		Cost:       make([]float64, len(results)),
	}

	for i, result := range results {
		response.Labels[i] = result.Date
		response.TokenUsage[i] = float64(result.Tokens)
		response.Cost[i] = result.Cost / 10000
	}

	return &ChartData{
		Labels: response.Labels,
		Data:   response.TokenUsage,
		Cost:   response.Cost,
	}, nil
}

// GetUsage returns token usage and cost data based on provided filters
// modelName, when non-empty, restricts the series to a single model (matched on
// the recorded model name, so an alias appears under its resolved name).
func GetUsage(db *gorm.DB, startDate, endDate time.Time, vendor string, llmID, appID *uint, interactionType *models.InteractionType, modelName string) (*models.MultiAxisChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date             string
		Tokens           int64
		Cost             float64
		PromptTokens     int64
		ResponseTokens   int64
		CacheWriteTokens int64
		CacheReadTokens  int64
	}

	query := src.Query.
		Select(models.UTCDaySQL(db)+` as date, 
			SUM(total_tokens) as tokens, 
			SUM(cost) as cost,
			COALESCE(SUM(prompt_tokens), 0) as prompt_tokens,
			COALESCE(SUM(response_tokens), 0) as response_tokens,
			COALESCE(SUM(COALESCE(cache_write_prompt_tokens, 0)), 0) as cache_write_tokens,
			COALESCE(SUM(COALESCE(cache_read_prompt_tokens, 0)), 0) as cache_read_tokens
		`)

	if vendor != "" {
		query = query.Where("vendor = ?", vendor)
	}
	if llmID != nil {
		query = query.Where("llm_id = ?", *llmID)
	}
	if appID != nil {
		query = query.Where("app_id = ?", *appID)
	}
	if interactionType != nil {
		query = query.Where("interaction_type = ?", *interactionType)
	}
	if modelName != "" {
		query = query.Where(modelNameSQL+" = ?", modelName)
	}

	err = query.Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &models.MultiAxisChartData{
		Labels: make([]string, len(results)),
		Datasets: []models.Dataset{
			{
				Label: "Total Tokens",
				Data:  make([]float64, len(results)),
				Yaxis: "y",
			},
			{
				Label: "Cost",
				Data:  make([]float64, len(results)),
				Yaxis: "y1",
			},
			{
				Label: "Prompt Tokens",
				Data:  make([]float64, len(results)),
				Yaxis: "y",
			},
			{
				Label: "Response Tokens",
				Data:  make([]float64, len(results)),
				Yaxis: "y",
			},
			{
				Label: "Cache Write Tokens",
				Data:  make([]float64, len(results)),
				Yaxis: "y",
			},
			{
				Label: "Cache Read Tokens",
				Data:  make([]float64, len(results)),
				Yaxis: "y",
			},
		},
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Datasets[0].Data[i] = float64(result.Tokens)
		chartData.Datasets[1].Data[i] = result.Cost / 10000
		chartData.Datasets[2].Data[i] = float64(result.PromptTokens)
		chartData.Datasets[3].Data[i] = float64(result.ResponseTokens)
		chartData.Datasets[4].Data[i] = float64(result.CacheWriteTokens)
		chartData.Datasets[5].Data[i] = float64(result.CacheReadTokens)
	}

	return chartData, nil
}

// GetTokenUsageAndCostForApp returns the token usage and total cost for a specific app over time
func GetTokenUsageAndCostForApp(db *gorm.DB, startDate, endDate time.Time, appID uint) (*models.MultiAxisChartData, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []struct {
		Date   string
		Tokens int64
		Cost   float64
	}

	err = src.Query.
		Select(models.UTCDaySQL(db)+" as date, SUM(total_tokens) as tokens, SUM(cost) as cost").
		Where("app_id = ?", appID).
		Group(models.UTCDaySQL(db)).
		Order("date").
		Find(&results).Error

	if err != nil {
		return nil, err
	}

	chartData := &models.MultiAxisChartData{
		Labels: make([]string, len(results)),
		Datasets: []models.Dataset{
			{
				Label: "Token Usage",
				Data:  make([]float64, len(results)),
				Yaxis: "y",
			},
			{
				Label: "Cost",
				Data:  make([]float64, len(results)),
				Yaxis: "y1",
			},
		},
	}

	for i, result := range results {
		chartData.Labels[i] = result.Date
		chartData.Datasets[0].Data[i] = float64(result.Tokens)
		chartData.Datasets[1].Data[i] = result.Cost / 10000
	}

	return chartData, nil
}

// VendorModelCost represents the total cost for a specific vendor and model
type VendorModelCost struct {
	Model            string  `json:"model"`
	ModelPriceID     *uint   `json:"modelPriceId"`
	TotalCost        float64 `json:"totalCost"`
	PromptCost       float64 `json:"promptCost"`
	ResponseCost     float64 `json:"responseCost"`
	CacheWriteCost   float64 `json:"cacheWriteCost"`
	CacheReadCost    float64 `json:"cacheReadCost"`
	TotalTokens      int64   `json:"totalTokens"` // Total of all token types
	PromptTokens     int64   `json:"promptTokens"`
	ResponseTokens   int64   `json:"responseTokens"`
	CacheWriteTokens int64   `json:"cacheWriteTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens"`
	// Usage columns backing the "Models in use" view on the LLM details page.
	RequestCount int64    `json:"requestCount"`
	AppCount     int64    `json:"appCount"`
	LastUsed     ScanTime `json:"lastUsed"`
}

// costBreakdownSQL is the prompt_cost, response_cost, cache_write_cost
// and cache_read_cost aggregates of GetTotalCostPerVendorAndModel.
//
// Each row's components are priced at today's price of the model the row was
// billed under, billing unset cache prices the way models.CachePricesFor
// does, and then scaled by the row's recorded cost over that list cost. So
// the breakdown always adds up to total_cost (the recorded cost, which
// budgets bill): batch rows recorded at a price multiplier
// (models.IPriceAdjustedResponse) and rows whose price changed after they
// were recorded split their recorded cost in list-price proportions. A zero
// or missing list cost leaves the components unscaled (they are zero then
// anyway).
//
// "The model the row was billed under" follows the gateway's rule (proxy
// priceForExchange): the reported model (llm_chat_records.name, joined as
// model_prices) when it has a price, else the model the caller asked for
// (requested_model, joined as requested_prices). Vendors answer an alias
// with the snapshot it resolved to (gpt-5.5 comes back as
// gpt-5.5-2026-04-23), the snapshot has no price of its own, or only the
// all-zero row a lookup leaves behind, and the row was billed at the alias's
// price. Reading only the reported model's price made every component of
// such a row zero while its total was not.
//
// A summary of a sealed day (sealed: models.UsageRows) has its components, at
// the prices of when it was made.
func costBreakdownSQL(sealed bool) string {
	// reportedPriced mirrors proxy.unpriced: a row with all its rates zero
	// (or no row) is no price.
	reportedPriced := "(COALESCE(model_prices.cpt, 0) <> 0 OR COALESCE(model_prices.cpit, 0) <> 0 OR " +
		"COALESCE(model_prices.cache_write_pt, 0) <> 0 OR COALESCE(model_prices.cache_write_1h_pt, 0) <> 0 OR " +
		"COALESCE(model_prices.cache_read_pt, 0) <> 0)"
	rate := func(col string) string {
		return fmt.Sprintf("(CASE WHEN %s THEN COALESCE(model_prices.%s, 0) ELSE COALESCE(requested_prices.%s, 0) END)",
			reportedPriced, col, col)
	}
	cpit := rate("cpit")
	cachePrice := func(col string) string {
		return fmt.Sprintf("CASE WHEN %s = 0 THEN %s ELSE %s END", rate(col), cpit, rate(col))
	}
	prompt := "llm_chat_records.prompt_tokens * " + cpit
	response := "llm_chat_records.response_tokens * " + rate("cpt")
	// 5 minute writes at the cache write price, 1 hour writes at the 1 hour
	// price or, unset, the cache write price (models.CacheWrite1hPriceFor).
	// The 1 hour count is NULL on rows recorded before it existed.
	writePT := "(" + cachePrice("cache_write_pt") + ")"
	write1hTokens := "COALESCE(llm_chat_records.cache_write_1h_prompt_tokens, 0)"
	cacheWrite := fmt.Sprintf("((llm_chat_records.cache_write_prompt_tokens - %s) * %s + %s * (CASE WHEN %s = 0 THEN %s ELSE %s END))",
		write1hTokens, writePT, write1hTokens, rate("cache_write_1h_pt"), writePT, rate("cache_write_1h_pt"))
	cacheRead := "llm_chat_records.cache_read_prompt_tokens * (" + cachePrice("cache_read_pt") + ")"
	list := fmt.Sprintf("((%s) + (%s) + (%s) + (%s)) * 10000", prompt, response, cacheWrite, cacheRead)
	scale := fmt.Sprintf("COALESCE(llm_chat_records.cost / NULLIF(%s, 0), 1)", list)
	column := func(component, name string) string {
		if sealed {
			return fmt.Sprintf("SUM(COALESCE(llm_chat_records.%s, (%s) * 10000 * %s, 0)) as %s", name, component, scale, name)
		}
		return fmt.Sprintf("SUM(COALESCE((%s) * 10000 * %s, 0)) as %s", component, scale, name)
	}
	return strings.Join([]string{
		column(prompt, "prompt_cost"),
		column(response, "response_cost"),
		column(cacheWrite, "cache_write_cost"),
		column(cacheRead, "cache_read_cost"),
	}, ",\n\t\t\t")
}

// joinPrices joins the prices costBreakdownSQL reads to a query of
// llm_chat_records. A record has at most one of each.
func joinPrices(q *gorm.DB) *gorm.DB {
	return q.
		Joins("LEFT JOIN model_prices ON model_prices.model_name = llm_chat_records.name AND model_prices.vendor = llm_chat_records.vendor").
		// The price of the model the caller asked for, which the row was
		// billed at when the reported model has none (costBreakdownSQL).
		// Only the breakdown reads it: the grouping, and so the rows
		// returned, are unchanged.
		Joins("LEFT JOIN model_prices AS requested_prices ON requested_prices.model_name = llm_chat_records.requested_model AND requested_prices.vendor = llm_chat_records.vendor AND llm_chat_records.requested_model <> '' AND llm_chat_records.requested_model <> llm_chat_records.name")
}

// GetTotalCostPerVendorAndModel returns the total cost per vendor and model with detailed breakdowns
func GetTotalCostPerVendorAndModel(db *gorm.DB, startDate, endDate time.Time, interactionType *models.InteractionType, llmID *uint) ([]VendorModelCost, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var results []VendorModelCost

	query := joinPrices(src.Query).
		Select(`
			COALESCE(NULLIF(llm_chat_records.name, ''), 'Unknown') as model,
			model_prices.id as model_price_id,
			llm_chat_records.vendor,
			`+src.Requests()+` as request_count,
			COUNT(DISTINCT llm_chat_records.app_id) as app_count,
			`+models.LatestSQL(db, "llm_chat_records.time_stamp")+` as last_used,
			SUM(llm_chat_records.cost) as total_cost,
			`+costBreakdownSQL(src.Sealed)+`,
			SUM(COALESCE(llm_chat_records.total_tokens, 0)) as total_tokens,
			SUM(COALESCE(llm_chat_records.prompt_tokens, 0)) as prompt_tokens,
			SUM(COALESCE(llm_chat_records.response_tokens, 0)) as response_tokens,
			SUM(COALESCE(llm_chat_records.cache_write_prompt_tokens, 0)) as cache_write_tokens,
			SUM(COALESCE(llm_chat_records.cache_read_prompt_tokens, 0)) as cache_read_tokens
		`).
		Where("llm_chat_records.name IS NOT NULL")

	if interactionType != nil {
		query = query.Where("interaction_type = ?", *interactionType)
	}

	if llmID != nil {
		query = query.Where("llm_id = ?", *llmID)
	}

	err = query.Group("COALESCE(NULLIF(llm_chat_records.name, ''), 'Unknown'), model_prices.id, llm_chat_records.vendor").
		Order("total_cost DESC").
		Find(&results).Error

	// Apply division by 10000 after fetching results
	for i := range results {
		results[i].TotalCost = results[i].TotalCost / 10000
		results[i].PromptCost = results[i].PromptCost / 10000
		results[i].ResponseCost = results[i].ResponseCost / 10000
		results[i].CacheWriteCost = results[i].CacheWriteCost / 10000
		results[i].CacheReadCost = results[i].CacheReadCost / 10000
	}

	if err != nil {
		return nil, err
	}

	return results, nil
}

// ModelAppUsage is one app's usage of a specific model under a specific LLM
// entry. It answers "who is using model X?" with enough detail to contact the
// app owner.
type ModelAppUsage struct {
	AppID        uint     `json:"appId"`
	AppName      string   `json:"appName"`
	AppDeleted   bool     `json:"appDeleted"`
	OwnerUserID  uint     `json:"ownerUserId"`
	OwnerEmail   string   `json:"ownerEmail"`
	RequestCount int64    `json:"requestCount"`
	TotalTokens  int64    `json:"totalTokens"`
	TotalCost    float64  `json:"totalCost"`
	FirstUsed    ScanTime `json:"firstUsed"`
	LastUsed     ScanTime `json:"lastUsed"`
}

// GetAppsForModel returns every app that called the given model through the
// given LLM entry within the date range, most recently used first. The LLM
// scope matters: the same model name can sit under two LLM entries (two keys
// for the same vendor), and the question is asked from one provider's page.
// Soft-deleted apps are still returned so historical usage stays attributable;
// they are flagged rather than hidden.
func GetAppsForModel(db *gorm.DB, startDate, endDate time.Time, llmID uint, modelName string, interactionType *models.InteractionType) ([]ModelAppUsage, error) {
	src, err := readUsage(db, startDate, endDate)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		AppID        uint
		AppName      string
		AppDeleted   int
		OwnerUserID  uint
		OwnerEmail   string
		RequestCount int64
		TotalTokens  int64
		TotalCost    float64
		FirstUsed    ScanTime
		LastUsed     ScanTime
	}

	first := "llm_chat_records.time_stamp"
	if src.Sealed {
		first = "llm_chat_records.first_at"
	}
	query := src.Query.
		Joins("LEFT JOIN apps ON apps.id = llm_chat_records.app_id").
		Joins("LEFT JOIN users ON users.id = apps.user_id").
		Select(`
			llm_chat_records.app_id as app_id,
			COALESCE(apps.name, '') as app_name,
			CASE WHEN apps.deleted_at IS NULL THEN 0 ELSE 1 END as app_deleted,
			COALESCE(apps.user_id, 0) as owner_user_id,
			COALESCE(users.email, '') as owner_email,
			`+src.Requests()+` as request_count,
			SUM(COALESCE(llm_chat_records.total_tokens, 0)) as total_tokens,
			SUM(COALESCE(llm_chat_records.cost, 0)) as total_cost,
			`+models.EarliestSQL(db, first)+` as first_used,
			`+models.LatestSQL(db, "llm_chat_records.time_stamp")+` as last_used
		`).
		Where("llm_chat_records.llm_id = ?", llmID).
		Where("COALESCE(NULLIF(llm_chat_records.name, ''), 'Unknown') = ?", modelName)

	if interactionType != nil {
		query = query.Where("llm_chat_records.interaction_type = ?", *interactionType)
	}

	err = query.
		Group("llm_chat_records.app_id, apps.name, apps.deleted_at, apps.user_id, users.email").
		Find(&rows).Error
	if err != nil {
		return nil, err
	}

	results := make([]ModelAppUsage, len(rows))
	for i, row := range rows {
		name := row.AppName
		deleted := row.AppDeleted == 1
		if name == "" {
			// No apps row at all (hard-deleted or never synced); keep the ID visible.
			name = "Deleted app #" + strconv.Itoa(int(row.AppID))
			deleted = true
		}
		results[i] = ModelAppUsage{
			AppID:        row.AppID,
			AppName:      name,
			AppDeleted:   deleted,
			OwnerUserID:  row.OwnerUserID,
			OwnerEmail:   row.OwnerEmail,
			RequestCount: row.RequestCount,
			TotalTokens:  row.TotalTokens,
			TotalCost:    row.TotalCost / 10000,
			FirstUsed:    row.FirstUsed,
			LastUsed:     row.LastUsed,
		}
	}

	// Here, as SQLite would compare the times as text.
	slices.SortFunc(results, func(a, b ModelAppUsage) int {
		return cmp.Or(b.LastUsed.Compare(a.LastUsed.Time), cmp.Compare(a.AppID, b.AppID))
	})
	return results, nil
}

// GetChatLogsForChatID retrieves all chat log entries for a specific chat ID
func GetChatLogsForChatID(db *gorm.DB, chatID uint) ([]models.LLMChatLogEntry, error) {
	var chatLogs []models.LLMChatLogEntry

	err := db.Where("chat_id = ?", chatID).
		Order("time_stamp ASC").
		Find(&chatLogs).Error

	if err != nil {
		return nil, err
	}

	return chatLogs, nil
}

func minTime(times ...time.Time) time.Time {
	if len(times) == 0 {
		panic("no times provided")
	}
	m := times[0]
	for _, t := range times[1:] {
		if t.Before(m) {
			m = t
		}
	}
	return m
}

func maxTime(times ...time.Time) time.Time {
	if len(times) == 0 {
		panic("no times provided")
	}
	m := times[0]
	for _, t := range times[1:] {
		if t.After(m) {
			m = t
		}
	}
	return m
}

// GetBudgetUsage returns usage statistics for all LLMs and Apps that have costs, with optional date range.
// Each entity's monthly usage (Spent, Usage) is its spend in its current budget period, as budget
// enforcement counts it (see periodUsage), in Currency; a period that mixes currencies is reported
// in MixedCurrencySpend instead. TotalCost and TotalTokens cover the date range.
func GetBudgetUsage(db *gorm.DB, startDate, endDate *time.Time, llmID *uint) ([]models.BudgetUsage, error) {
	var result []models.BudgetUsage

	// Entities with records this calendar month are listed even outside the date range
	now := time.Now()
	startOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	// The month ends (exclusively) at the start of the next one
	endOfMonth := startOfMonth.AddDate(0, 1, 0)

	// Use provided date range for total cost calculation, or default to current month
	costStartDate := startOfMonth
	costEndDate := endOfMonth
	if startDate != nil {
		// Keep start date at beginning of day UTC
		costStartDate = time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, time.UTC)
	}
	if endDate != nil {
		// The end day is inclusive: the range ends (exclusively) at the next midnight UTC
		costEndDate = time.Date(endDate.Year(), endDate.Month(), endDate.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	}

	// Get LLM usage statistics
	var llmStats []budgetStats

	minDate := minTime(startOfMonth, endOfMonth, costStartDate, costEndDate)
	maxDate := maxTime(startOfMonth, endOfMonth, costStartDate, costEndDate)

	src, err := models.ReadUsage(db, minDate, maxDate)
	if err != nil {
		return nil, err
	}
	inCostRange := models.TimeRange(db, "time_stamp", costStartDate, costEndDate)

	// Get LLM usage with proper handling of NULL and 0 values
	llmQuery := src.Query.
		Select(`
			llm_chat_records.llm_id,
			COALESCE(llms.name, NULLIF(llm_chat_records.vendor, ''), 'Unknown') AS name,
			SUM(CASE WHEN ? THEN COALESCE(cost, 0) ELSE 0 END) AS total_cost,
			SUM(CASE WHEN ? THEN COALESCE(total_tokens, 0) ELSE 0 END) AS total_tokens,
			llms.monthly_budget,
			llms.budget_start_date
	`, inCostRange, inCostRange).
		Joins("LEFT JOIN llms ON llm_chat_records.llm_id = llms.id AND llms.deleted_at IS NULL").
		Group("llm_chat_records.llm_id, COALESCE(llms.name, NULLIF(llm_chat_records.vendor, ''), 'Unknown'), llms.monthly_budget, llms.budget_start_date")

	if llmID != nil {
		llmQuery = llmQuery.Where("llms.id = ?", *llmID)
	}

	if err := llmQuery.Debug().Find(&llmStats).Error; err != nil {
		return nil, err
	}

	if err := periodUsage(db, "llm_id", &models.LLM{}, llmStats, now); err != nil {
		return nil, err
	}
	for _, stat := range llmStats {
		stat.TotalCost = stat.TotalCost / 10000
		result = append(result, stat.toBudgetUsage("LLM"))
	}

	// Get App usage statistics
	var appStats []budgetStats

	// Get App usage with proper handling of NULL and 0 values
	if err := src.Query.
		Select(`
        COALESCE(llm_chat_records.app_id, 0) AS llm_id,
        COALESCE(apps.name, 'Tyk AI Studio Chat') AS name,
        SUM(CASE WHEN ? THEN COALESCE(cost, 0) ELSE 0 END) AS total_cost,
        SUM(CASE WHEN ? THEN COALESCE(total_tokens, 0) ELSE 0 END) AS total_tokens,
        apps.monthly_budget,
        apps.budget_start_date,
        COALESCE(apps.user_id, 0) AS user_id,
        COALESCE(users.email, CASE WHEN apps.id IS NOT NULL THEN 'Unknown User' ELSE NULL END) AS user_email
    `, inCostRange, inCostRange).
		Joins("LEFT JOIN apps ON llm_chat_records.app_id = apps.id AND apps.deleted_at IS NULL").
		Joins("LEFT JOIN users ON apps.user_id = users.id AND users.deleted_at IS NULL").
		Group("COALESCE(llm_chat_records.app_id, 0), COALESCE(apps.name, 'Tyk AI Studio Chat'), apps.monthly_budget, apps.budget_start_date, COALESCE(apps.user_id, 0), user_email").
		Find(&appStats).Error; err != nil {
		return nil, err
	}

	if err := periodUsage(db, "app_id", &models.App{}, appStats, now); err != nil {
		return nil, err
	}
	for _, stat := range appStats {
		stat.TotalCost = stat.TotalCost / 10000
		result = append(result, stat.toBudgetUsage("App"))
	}

	return result, nil
}

// periodUsage sets each stat's MonthlyUsage and Currency to the entity's
// spend in its current budget period and its currency, as budget enforcement
// counts it; a period that mixes currencies (which enforcement refuses) gets
// MixedCurrency, the spend by currency, and a MonthlyUsage of 0. The period
// is budget.Period of the entity's budget_period and budget_start_date at
// now (monthly from the 1st, in server-local time, when unset or the entity
// is gone), with no upper bound. column is the llm_chat_records column the
// stats are grouped by; owner (an App or LLM) names the table the period
// is read from.
func periodUsage(db *gorm.DB, column string, owner interface{}, stats []budgetStats, now time.Time) error {
	if len(stats) == 0 {
		return nil
	}
	ids := make([]uint, 0, len(stats))
	for _, st := range stats {
		ids = append(ids, st.LLMID)
	}
	var owners []struct {
		ID              uint
		BudgetPeriod    string
		BudgetStartDate *time.Time
	}
	if err := db.Model(owner).Select("id", "budget_period", "budget_start_date").Where("id IN ?", ids).Scan(&owners).Error; err != nil {
		return err
	}
	kinds := make(map[uint]budget.PeriodKind, len(owners))
	anchors := make(map[uint]*time.Time, len(owners))
	for _, o := range owners {
		kinds[o.ID] = budget.PeriodKind(o.BudgetPeriod)
		anchors[o.ID] = o.BudgetStartDate
	}

	// One query per distinct period start.
	groups := map[time.Time][]uint{}
	periods := make(map[uint][2]time.Time, len(ids))
	for _, id := range ids {
		start, next := budget.Period(kinds[id], anchors[id], now)
		groups[start] = append(groups[start], id)
		periods[id] = [2]time.Time{start, next}
	}
	spent := make(map[uint]map[string]float64, len(ids))
	for start, group := range groups {
		var rows []struct {
			ID       uint
			Currency string
			Total    float64
		}
		if err := db.Model(&models.LLMChatRecord{}).
			Select("COALESCE("+column+", 0) AS id, "+budget.CurrencySQL+" AS currency, COALESCE(SUM(cost), 0) AS total").
			Where("COALESCE("+column+", 0) IN ? AND time_stamp >= ?", group, start).
			Group("COALESCE(" + column + ", 0), " + budget.CurrencySQL).
			Scan(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			spent[r.ID] = budget.AddCurrencies(spent[r.ID], map[string]float64{r.Currency: r.Total / 10000})
		}
	}
	for i := range stats {
		stats[i].Currency, stats[i].MonthlyUsage, stats[i].MixedCurrency = budget.SplitCurrency(spent[stats[i].LLMID])
		p := periods[stats[i].LLMID]
		stats[i].PeriodStart, stats[i].PeriodEnd = &p[0], &p[1]
	}
	return nil
}

// proxyLogSearch filters proxy logs by a search term: an exact request id
// (ours or the caller's) or text in the request or response body.
func proxyLogSearch(query *gorm.DB, search string) *gorm.DB {
	searchPattern := "%" + search + "%"
	// Qualified, so it also works on a query that joins another table.
	return query.Where("proxy_logs.request_id = ? OR proxy_logs.client_request_id = ? OR proxy_logs.request_body LIKE ? OR proxy_logs.response_body LIKE ?",
		search, search, searchPattern, searchPattern)
}

// GetProxyLogsForAppID returns paginated proxy logs for a specific app
// Optional search parameter: a request id, or text in request_body or response_body
func GetProxyLogsForAppID(db *gorm.DB, startDate, endDate time.Time, appID uint, page, pageSize int, search string) ([]models.ProxyLog, int64, error) {
	var proxyLogs []models.ProxyLog
	var totalCount int64

	// Build base query
	query := db.Model(&models.ProxyLog{}).
		Where("app_id = ? AND time_stamp >= ? AND time_stamp < ?", appID, startDate, endDate)

	// Add search filter if provided
	if search != "" {
		query = proxyLogSearch(query, search)
	}

	// Count total records
	err := query.Count(&totalCount).Error
	if err != nil {
		return nil, 0, err
	}

	// Retrieve paginated records
	offset := (page - 1) * pageSize
	err = query.Order("time_stamp DESC").
		Offset(offset).
		Limit(pageSize).
		Find(&proxyLogs).Error

	if err != nil {
		return nil, 0, err
	}

	return proxyLogs, totalCount, nil
}

// GetProxyLogsWithLatencyForApp returns paginated proxy logs for a specific
// app, newest first, each with the fields of its chat record.
// GetProxyLogsForAppID is the same list without them, for callers that page
// through the logs (log export).
// Optional search parameter: a request id, or text in request_body or response_body
func GetProxyLogsWithLatencyForApp(db *gorm.DB, startDate, endDate time.Time, appID uint, page, pageSize int, search string, filter ProxyLogFilter) ([]ProxyLogLatency, int64, error) {
	q := db.Model(&models.ProxyLog{}).
		Where("proxy_logs.app_id = ? AND proxy_logs.time_stamp >= ? AND proxy_logs.time_stamp < ?", appID, startDate, endDate)
	if search != "" {
		q = proxyLogSearch(q, search)
	}
	q, err := filterProxyLogs(q, []ProxyLogFilter{filter})
	if err != nil {
		return nil, 0, err
	}
	q = q.Session(&gorm.Session{})
	var totalCount int64
	if err := q.Count(&totalCount).Error; err != nil || totalCount == 0 {
		return nil, 0, err
	}
	rows, err := proxyLogsNewestPage(db, q, filter.onChatRecord(), (page-1)*pageSize, pageSize)
	if err != nil {
		return nil, 0, err
	}
	return rows, totalCount, nil
}

// Proxy log orders for GetProxyLogsWithLatencyForLLM.
const (
	// ProxyLogSortTime is newest first (the default).
	ProxyLogSortTime = "time"
	// ProxyLogSortLatency is slowest first by the end-to-end latency of the
	// attempt's chat record; attempts without one come last, newest first.
	ProxyLogSortLatency = "latency"
)

// ValidProxyLogSort reports whether sort is "", ProxyLogSortTime or
// ProxyLogSortLatency.
func ValidProxyLogSort(sort string) bool {
	return sort == "" || sort == ProxyLogSortTime || sort == ProxyLogSortLatency
}

// ProxyLogLatency is a proxy log with what only its chat record has: the
// latency, and the version flag, type mismatch and managed policy checksum of a coding agent
// (empty when unknown). For the latency (TAS-135 LP11): LatencyMS is the record's end-to-end total_time_ms and
// TTFTMS its time to first token (streams only). Both are nil for an
// attempt without a chat record: a failed failover rung, a refusal, or a
// row without a request id.
type ProxyLogLatency struct {
	models.ProxyLog
	LatencyMS *int64 `gorm:"column:latency_ms"`
	TTFTMS    *int64 `gorm:"column:ttft_ms"`

	AgentVersionFlag      models.AgentVersionFlag  `gorm:"column:agent_version_flag"`
	AgentTypeMismatch     models.AgentTypeMismatch `gorm:"column:agent_type_mismatch"`
	ManagedPolicyChecksum string                   `gorm:"column:managed_policy_checksum"`
}

// proxyLogsForLLM is the proxy logs of one LLM in [startDate, endDate),
// matching search when it is set. It filters by the specific LLM entry that
// handled the request, not by vendor type: two LLM entries can share a
// vendor (e.g. two Anthropic entries with different API keys) and must
// remain isolated in the detail view. Columns are qualified, so the query
// can join llm_chat_records.
func proxyLogsForLLM(db *gorm.DB, startDate, endDate time.Time, llmID uint, search string) *gorm.DB {
	q := db.Model(&models.ProxyLog{}).
		Where("proxy_logs.llm_id = ? AND proxy_logs.time_stamp >= ? AND proxy_logs.time_stamp < ?", llmID, startDate, endDate)
	if search != "" {
		q = proxyLogSearch(q, search)
	}
	return q
}

// GetProxyLogsForLLM returns paginated proxy logs for a specific LLM, newest
// first. Optional search parameter: a request id, or text in request_body or
// response_body.
func GetProxyLogsForLLM(db *gorm.DB, startDate, endDate time.Time, llmID uint, page, pageSize int, search string) ([]models.ProxyLog, int64, error) {
	var totalCount int64
	if err := proxyLogsForLLM(db, startDate, endDate, llmID, search).Count(&totalCount).Error; err != nil {
		return nil, 0, err
	}
	var proxyLogs []models.ProxyLog
	offset := (page - 1) * pageSize
	if err := proxyLogsForLLM(db, startDate, endDate, llmID, search).
		Order("proxy_logs.time_stamp DESC").Offset(offset).Limit(pageSize).
		Find(&proxyLogs).Error; err != nil {
		return nil, 0, err
	}
	return proxyLogs, totalCount, nil
}

// GetProxyLogsWithLatencyForLLM returns paginated proxy logs for a specific
// LLM, each with the latency of its chat record, newest first or, with
// ProxyLogSortLatency, slowest first (TAS-135 LP11). GetProxyLogsForLLM is
// the same list without the latency, for callers that page through the
// logs (log export). An unknown sort is an error.
// Optional search parameter: a request id, or text in request_body or response_body
func GetProxyLogsWithLatencyForLLM(db *gorm.DB, startDate, endDate time.Time, llmID uint, page, pageSize int, search, sort string, filters ...ProxyLogFilter) ([]ProxyLogLatency, int64, error) {
	if !ValidProxyLogSort(sort) {
		return nil, 0, fmt.Errorf("unknown proxy log sort %q", sort)
	}
	q, err := filterProxyLogs(proxyLogsForLLM(db, startDate, endDate, llmID, search), filters)
	if err != nil {
		return nil, 0, err
	}
	q = q.Session(&gorm.Session{})
	var totalCount int64
	if err := q.Count(&totalCount).Error; err != nil || totalCount == 0 {
		return nil, 0, err
	}

	offset := (page - 1) * pageSize
	var proxyLogs []ProxyLogLatency
	if sort == ProxyLogSortLatency {
		proxyLogs, err = proxyLogsSlowestPage(db, q, llmID, offset, pageSize)
	} else {
		proxyLogs, err = proxyLogsNewestPage(db, q, slices.ContainsFunc(filters, ProxyLogFilter.onChatRecord), offset, pageSize)
	}
	if err != nil {
		return nil, 0, err
	}
	return proxyLogs, totalCount, nil
}

// proxyLogChatRecords is the chat record of each (request_id, llm_id), at
// most one, so the join never multiplies proxy log rows. The key is not
// unique: a guardrail judge call records its usage under the judge LLM with
// the judged request's id (when the judge LLM is the LLM that served the
// request, both records match), and a failover chain naming the same LLM
// twice writes a record per answering attempt. Judge records are left out
// (their latency is the judge's, not the request's), and of the rest the
// latest by id is taken. A total_time_ms or ttft_ms of 0 or less was not
// measured (older rows, native batch, async results): it reads as NULL, so
// it shows "–" and sorts last like an attempt without a record, never as
// the fastest. It reads only records with a request id, the only ones a
// proxy log can match; callers narrow it to an LLM or to request ids.
func proxyLogChatRecords(db *gorm.DB) *gorm.DB {
	return db.Session(&gorm.Session{NewDB: true}).Table("llm_chat_records c").
		Select("c.request_id, c.llm_id, " +
			"CASE WHEN c.total_time_ms > 0 THEN c.total_time_ms END AS total_time_ms, " +
			"CASE WHEN c.ttft_ms > 0 THEN c.ttft_ms END AS ttft_ms, " +
			"c.agent_version_flag, c.agent_type_mismatch, c.managed_policy_checksum").
		Where("c.request_id <> '' AND c.deleted_at IS NULL AND " + models.NotOwnCallSQL("c.")).
		Where("NOT EXISTS (SELECT 1 FROM llm_chat_records c2 WHERE c2.request_id = c.request_id AND c2.llm_id = c.llm_id" +
			" AND c2.deleted_at IS NULL AND " + models.NotOwnCallSQL("c2.") + " AND c2.id > c.id)")
}

// proxyLogChatRecordJoin joins each attempt to its chat record: the one with
// its request id from the same LLM. Every failover attempt of a request
// shares the request id, and each rung that got an answer wrote its own
// chat record. A row without a request id (older rows) has none.
const proxyLogChatRecordJoin = "LEFT JOIN (?) r ON r.request_id = proxy_logs.request_id AND r.llm_id = proxy_logs.llm_id AND proxy_logs.request_id <> ''"

// proxyLogNewestOrder is newest first, on the table or subquery t.
func proxyLogNewestOrder(t string) string {
	return t + ".time_stamp DESC, " + t + ".id DESC"
}

// proxyLogSlowestOrder is slowest first by latency, rows without a latency
// last, then newest first on the table or subquery t. Portable (no NULLS
// LAST).
func proxyLogSlowestOrder(latency, t string) string {
	return "CASE WHEN " + latency + " IS NULL THEN 1 ELSE 0 END, " + latency + " DESC, " + proxyLogNewestOrder(t)
}

// proxyLogsNewestPage is a page of q's rows (proxy logs of llmID), newest
// first, each with its chat record's fields. The page is read from
// proxy_logs alone (the time index), then the records are looked up for that
// page's request ids only, so the cost does not depend on how many chat
// records the LLM has or on the planner flattening a joined subquery.
//
// flagged is that q keeps only flagged calls. They can be rare, and walking
// the time index until a page is full would then look up every call of the
// range (Postgres, 500k calls and none flagged: 6 s). Their ids are picked
// first, in an order no index serves, which costs about as much as the count.
func proxyLogsNewestPage(db, q *gorm.DB, flagged bool, offset, limit int) ([]ProxyLogLatency, error) {
	var logs []models.ProxyLog
	if flagged {
		var ids []uint
		if err := q.Order("COALESCE(proxy_logs.time_stamp, proxy_logs.created_at) DESC, proxy_logs.id DESC").
			Offset(offset).Limit(limit).Pluck("proxy_logs.id", &ids).Error; err != nil || len(ids) == 0 {
			return nil, err
		}
		q, offset = db.Session(&gorm.Session{NewDB: true}).Where("proxy_logs.id IN ?", ids), 0
	}
	if err := q.Order(proxyLogNewestOrder("proxy_logs")).Offset(offset).Limit(limit).Find(&logs).Error; err != nil {
		return nil, err
	}
	return withChatRecords(db, logs)
}

// withChatRecords is each of logs with its chat record's fields.
func withChatRecords(db *gorm.DB, logs []models.ProxyLog) ([]ProxyLogLatency, error) {
	ids := make([]string, 0, len(logs))
	for _, l := range logs {
		if l.RequestID != "" {
			ids = append(ids, l.RequestID)
		}
	}
	type attempt struct {
		RequestID string
		LLMID     uint
	}
	type record struct {
		RequestID             string `gorm:"column:request_id"`
		LLMID                 uint   `gorm:"column:llm_id"`
		TotalTimeMS           *int64 `gorm:"column:total_time_ms"`
		TTFTMS                *int64 `gorm:"column:ttft_ms"`
		AgentVersionFlag      models.AgentVersionFlag
		AgentTypeMismatch     models.AgentTypeMismatch
		ManagedPolicyChecksum string
	}
	byAttempt := map[attempt]record{}
	if len(ids) > 0 {
		var found []record
		if err := proxyLogChatRecords(db).Where("c.request_id IN ?", ids).Scan(&found).Error; err != nil {
			return nil, err
		}
		for _, f := range found {
			byAttempt[attempt{f.RequestID, f.LLMID}] = f
		}
	}
	rows := make([]ProxyLogLatency, len(logs))
	for i, l := range logs {
		rows[i].ProxyLog = l
		if l.RequestID != "" {
			f := byAttempt[attempt{l.RequestID, l.LLMID}]
			rows[i].LatencyMS, rows[i].TTFTMS = f.TotalTimeMS, f.TTFTMS
			rows[i].AgentVersionFlag, rows[i].AgentTypeMismatch, rows[i].ManagedPolicyChecksum = f.AgentVersionFlag, f.AgentTypeMismatch, f.ManagedPolicyChecksum
		}
	}
	return rows, nil
}

// proxyLogsSlowestPage is the page of q's rows in proxyLogSlowestOrder, each
// joined to its chat record, read narrow first: the page's ids and
// latencies are picked from the join without the wide body columns, then
// only those rows are read whole. Sorting every row of the range with its bodies spilled
// gigabytes to disk on Postgres (35 days, 3M rows: 6.5 s, against about 4 s
// narrow first; LP11, recorded in the epic DESIGN).
func proxyLogsSlowestPage(db, q *gorm.DB, llmID uint, offset, limit int) ([]ProxyLogLatency, error) {
	top := q.Joins(proxyLogChatRecordJoin, proxyLogChatRecords(db).Where("c.llm_id = ?", llmID)).
		Select("proxy_logs.id AS id, proxy_logs.time_stamp AS time_stamp, r.total_time_ms AS latency_ms, r.ttft_ms AS ttft_ms, " +
			"r.agent_version_flag AS agent_version_flag, r.agent_type_mismatch AS agent_type_mismatch, r.managed_policy_checksum AS managed_policy_checksum").
		Order(proxyLogSlowestOrder("r.total_time_ms", "proxy_logs")).Offset(offset).Limit(limit)
	var rows []ProxyLogLatency
	err := db.Session(&gorm.Session{NewDB: true}).Table("proxy_logs").
		Joins("JOIN (?) top ON top.id = proxy_logs.id", top).
		Select("proxy_logs.*, top.latency_ms AS latency_ms, top.ttft_ms AS ttft_ms, " +
			"top.agent_version_flag AS agent_version_flag, top.agent_type_mismatch AS agent_type_mismatch, top.managed_policy_checksum AS managed_policy_checksum").
		Order(proxyLogSlowestOrder("top.latency_ms", "top")).
		Scan(&rows).Error
	return rows, err
}
