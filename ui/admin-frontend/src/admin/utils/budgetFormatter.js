// Get current date (allows for mocking in tests)
export const getNow = () => new Date();

// Midnight UTC on day of the month (month may run past either end of the
// year), or on the month's last day when it has fewer days.
const anchorIn = (year, month, day) => {
	const last = new Date(Date.UTC(year, month + 1, 0)).getUTCDate();
	return new Date(Date.UTC(year, month, Math.min(day, last)));
};

// Budget period kinds (budget_period). "" (unset) and anything unknown are
// monthly, as in services/budget.PeriodKind.Effective.
export const effectivePeriod = (kind) => (kind === "weekly" || kind === "daily" ? kind : "monthly");

// The budget period kinds (budget_period) a period selector offers.
export const PERIOD_OPTIONS = [
	{ value: "monthly", label: "Monthly" },
	{ value: "weekly", label: "Weekly" },
	{ value: "daily", label: "Daily" },
];

// "Monthly", "Weekly" or "Daily".
export const periodLabel = (kind) => {
	const k = effectivePeriod(kind);
	return k.charAt(0).toUpperCase() + k.slice(1);
};

// The unit a budget renews in: "month", "week" or "day".
export const periodUnit = (kind) => ({ weekly: "week", daily: "day" })[effectivePeriod(kind)] || "month";

// The label of a budget amount: "Budget (weekly)".
export const budgetLabel = (kind) => `Budget (${effectivePeriod(kind)})`;

const DAY_MS = 24 * 60 * 60 * 1000;

// isoWeekAnchor is a Monday, so weekly periods with no start date are ISO
// weeks.
const isoWeekAnchor = Date.UTC(1970, 0, 5);

// The current budget period, for callers without the one the API computed:
// the same rule as services/budget.Period, in UTC. Monthly runs from the
// reference date's day of month (the 1st when there is none), anchor days
// 29-31 clamped to a short month's last day; weekly in seven-day steps from
// the reference date's day (a Monday when there is none); daily from
// midnight. Returns [start, next period's start].
const estimateBudgetPeriod = (referenceDate, kind) => {
	const now = getNow();
	const ref = referenceDate ? new Date(referenceDate) : null;
	switch (effectivePeriod(kind)) {
		case "weekly": {
			const anchor = ref ? Date.UTC(ref.getUTCFullYear(), ref.getUTCMonth(), ref.getUTCDate()) : isoWeekAnchor;
			const weeks = Math.floor((now.getTime() - anchor) / (7 * DAY_MS));
			const start = new Date(anchor + weeks * 7 * DAY_MS);
			return [start, new Date(start.getTime() + 7 * DAY_MS)];
		}
		case "daily": {
			const start = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate()));
			return [start, new Date(start.getTime() + DAY_MS)];
		}
		default: {
			const day = ref ? ref.getUTCDate() : 1;
			let start = anchorIn(now.getUTCFullYear(), now.getUTCMonth(), day);
			if (now < start) {
				start = anchorIn(now.getUTCFullYear(), now.getUTCMonth() - 1, day);
			}
			return [start, anchorIn(start.getUTCFullYear(), start.getUTCMonth() + 1, day)];
		}
	}
};

// "Feb 28 - Mar 30" for a period from start to (excluding) next, both
// midnight UTC; a single day is "Dec 2".
const formatPeriod = (start, next) => {
	const last = new Date(next.getTime());
	last.setUTCDate(last.getUTCDate() - 1);
	const label = (date) => `${date.toLocaleString("default", { month: "short", timeZone: "UTC" })} ${date.getUTCDate()}`;
	return last.getTime() <= start.getTime() ? label(start) : `${label(start)} - ${label(last)}`;
};

// The period the API computed (as enforcement does): periodStart is its
// first day and periodEnd the next period's start. The calendar date is read
// from the timestamp as the server wrote it, so the browser's time zone
// cannot shift it.
export const formatApiPeriod = (periodStart, periodEnd) => {
	const day = (iso) => {
		const [y, m, d] = String(iso).slice(0, 10).split("-").map(Number);
		return new Date(Date.UTC(y, m - 1, d));
	};
	return formatPeriod(day(periodStart), day(periodEnd));
};

// A budget of null (or undefined) is "no limit"; 0 is a budget of zero.
export const formatBudgetDisplay = (item) => {
	const monthlyBudget = item.budget ?? item.monthlyBudget;
	const budgetStartDate = item.budgetStartDate;
	const budgetPeriod = item.budgetPeriod ?? item.budget_period;
	const spent = item.spent || item.currentUsage || 0;

	if (monthlyBudget === null || monthlyBudget === undefined) {
		return "No limit";
	}
	if (Number(monthlyBudget) === 0) {
		return "$0.00 (nothing may be spent; requests are refused)";
	}

	const usagePercent = (spent / monthlyBudget) * 100 || 0;
	const currentUsage = spent;

	// The period the API computed when the caller has it; otherwise the
	// same rule worked out here.
	const periodStart = item.periodStart ?? item.period_start;
	const periodEnd = item.periodEnd ?? item.period_end;
	const period = periodStart && periodEnd
		? formatApiPeriod(periodStart, periodEnd)
		: formatPeriod(...estimateBudgetPeriod(budgetStartDate, budgetPeriod));

	// A budget's currency is implied by its spend (item.currency); none or
	// USD shows as dollars.
	const money = (v) => {
		const amount = parseFloat(v).toFixed(2);
		return item.currency && item.currency !== "USD" ? `${item.currency} ${amount}` : `$${amount}`;
	};
	return `${money(monthlyBudget)} (${parseFloat(usagePercent).toFixed(1)}% used, ${money(currentUsage)}) for ${period}`;
};
