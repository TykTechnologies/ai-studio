package retention

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/ledger"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
)

const (
	// budgetDays covers the longest budget period (services/budget, monthly:
	// 31 days), and one day because a cutoff is not on a day's start.
	budgetDays = 31 + 1
	// lastSeenDays is how far back an agent's "last seen" looks (lastSeenDays
	// in api/app_activity_handlers.go).
	lastSeenDays = 90
)

// Consumer names something that reads a data set.
type Consumer string

const (
	Budgets            Consumer = "budgets"
	SpendAnomalies     Consumer = "spend anomalies"
	PerformanceRollups Consumer = "performance rollups"
	ContextLedger      Consumer = "context ledger"

	ProjectExport      Consumer = "project export"
	CodingSessions     Consumer = "coding sessions"
	WhatIf             Consumer = "what-if"
	LogExport          Consumer = "log export"
	AgentLastSeen      Consumer = "agent last seen"
	ComplianceOverview Consumer = "compliance overview"
	GuardrailReports   Consumer = "guardrail block reports"
)

// Limits are what a data set's readers ask of its retention period.
type Limits struct {
	// Minimum is the shortest period allowed, in days. SetBy are the consumers
	// that need that many; none when it is only the shortest there is.
	Minimum int
	SetBy   []Consumer
	// Warnings are the consumers that show less with a period.
	Warnings []Warning
}

// Warning is a consumer that works with a shorter period but shows less.
type Warning struct {
	Consumer Consumer
	// Below is the period, in days, from which on it shows everything; 0 when
	// any period cuts it short.
	Below   int
	Message string
}

// WarningsFor returns the warnings that apply to a period of days, none for nil
// (everything is kept).
func (l Limits) WarningsFor(days *int) []Warning {
	var out []Warning
	for _, w := range l.Warnings {
		if days != nil && (w.Below == 0 || *days < w.Below) {
			out = append(out, w)
		}
	}
	return out
}

func (l Limits) because() string {
	if len(l.SetBy) == 0 {
		return ""
	}
	names := make([]string, len(l.SetBy))
	for i, c := range l.SetBy {
		names[i] = string(c)
	}
	return fmt.Sprintf(" (needed by: %s)", strings.Join(names, ", "))
}

// need is how many days of a data set a consumer can't do without.
type need struct {
	consumer Consumer
	days     int
}

// strictest returns the largest need and who has it.
func strictest(needs []need) (days int, by []Consumer) {
	days = 1
	for _, n := range needs {
		if n.days > days {
			days, by = n.days, nil
		}
		if n.days == days {
			by = append(by, n.consumer)
		}
	}
	return days, by
}

// Limits returns the limits of a data set as they are now: they follow the
// configuration and the ledger's settings, so a saved period can fall below
// them later.
func (s *Service) Limits(ctx context.Context, dataset models.RetentionDataset) (Limits, error) {
	needs, err := s.needs(ctx, dataset)
	if err != nil {
		return Limits{}, err
	}
	l := Limits{Warnings: warnings[dataset]}
	l.Minimum, l.SetBy = strictest(needs)
	return l, nil
}

func (s *Service) needs(ctx context.Context, dataset models.RetentionDataset) ([]need, error) {
	// The roller recomputes whole hours from the raw rows. 0 is the default, as
	// for services/performance. More than maxDays only has to rule out every
	// period; adding to it could overflow.
	performance := need{PerformanceRollups, min(cmp.Or(max(s.conf.RetentionDays, 0), config.DefaultPerformanceRetentionDays), maxDays) + 1}
	switch dataset {
	case models.RetentionChatRecords:
		ledgerDays, err := ledger.ChatRecordDays(s.db.WithContext(ctx))
		if err != nil {
			return nil, err
		}
		return []need{
			{Budgets, budgetDays},
			{SpendAnomalies, int(spendanomaly.RollupRetention/(24*time.Hour)) + 1},
			performance,
			{ContextLedger, ledgerDays},
		}, nil
	case models.RetentionProxyLogs:
		return []need{performance}, nil
	case models.RetentionComplianceEvents:
		return nil, nil
	}
	return nil, fmt.Errorf("%w: unknown data set %q", ErrInvalid, dataset)
}

// The windows of WhatIf and AgentLastSeen start at a UTC midnight, so they reach
// into one day more than they have.
var warnings = map[models.RetentionDataset][]Warning{
	models.RetentionChatRecords: {
		{ProjectExport, 0, "Record-level project exports leave out removed records."},
		{CodingSessions, 0, "Coding sessions lose the detail of removed calls."},
		{WhatIf, ledger.MaxWhatIfDays + 1, fmt.Sprintf("What-if runs cover up to %d days, but only the days that are kept.", ledger.MaxWhatIfDays)},
		{ComplianceOverview, 0, "The Compliance overview leaves the spend of removed days out of its figures."},
	},
	models.RetentionProxyLogs: {
		{LogExport, 0, "Log exports leave out removed logs."},
		{AgentLastSeen, lastSeenDays + 1, fmt.Sprintf("When an agent was last seen covers %d days, but only the days that are kept.", lastSeenDays)},
		{ComplianceOverview, 0, "The Compliance overview shows nothing for removed days."},
	},
	models.RetentionComplianceEvents: {
		{ComplianceOverview, 0, "The Compliance overview shows nothing for removed days, and its trend needs the period before the one shown."},
		{GuardrailReports, 0, "Guardrail block reports leave out removed events."},
	},
}
