import { formatMoney, formatCurrencySpend } from '../../../../portal/utils/currency';

// Governance figures (DESIGN section 13) come by currency and are never
// added across currencies: a map with one currency prints as one amount,
// one with several prints the split and is flagged as mixed.

/** True when a by-currency map holds more than one currency. */
export const isMixed = (spend) => Object.keys(spend || {}).length > 1;

/** "$12.50", "EUR 3.00", or "EUR 2.00, USD 1.00" for a mixed map; "$0.00" when empty. */
export const formatSpend = (spend) => {
  const entries = Object.entries(spend || {});
  if (entries.length === 0) return formatMoney(0);
  if (entries.length === 1) return formatMoney(Number(entries[0][1]), entries[0][0]);
  return formatCurrencySpend(spend);
};

/** The single currency of a by-currency map ('' when empty, null when mixed). */
export const currencyOf = (spend) => {
  const keys = Object.keys(spend || {});
  if (keys.length === 0) return '';
  return keys.length === 1 ? keys[0] : null;
};

/** An amount in the period's currency (from its by-currency split). */
export const formatPeriodAmount = (value, period) => {
  if (value === null || value === undefined) return '—';
  return formatMoney(Number(value), currencyOf(period?.spent_by_currency) || '');
};

/** A budget ceiling, or "No ceiling". */
export const formatCeiling = (period) =>
  period?.monthly_budget === null || period?.monthly_budget === undefined
    ? 'No ceiling'
    : formatPeriodAmount(period.monthly_budget, period);

export const formatCount = (n) => Number(n || 0).toLocaleString();

export const formatPercent = (n) => (n === null || n === undefined ? '—' : `${Number(n).toFixed(1)}%`);

export const formatDay = (value) => {
  if (!value) return '—';
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? '—' : d.toLocaleDateString(undefined, { timeZone: 'UTC' });
};

export const formatDateTime = (value) => {
  if (!value) return 'Never';
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? 'Never' : d.toLocaleString();
};

/** "1 Dec – 31 Dec": a period's dates (end exclusive, shown inclusive). */
export const formatPeriodDates = (period) => {
  if (!period?.period_start || !period?.period_end) return '';
  const end = new Date(new Date(period.period_end).getTime() - 1);
  return `${formatDay(period.period_start)} – ${formatDay(end)}`;
};

const ymd = (d) => d.toISOString().slice(0, 10);

/** The default range: the 30 days up to today (UTC), as the API defaults. */
export const defaultRange = (now = new Date()) => {
  const end = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate()));
  const start = new Date(end.getTime() - 29 * 86400000);
  return { start_date: ymd(start), end_date: ymd(end) };
};

/**
 * A member is near their allocation at 80% and over it at 100%. These are the
 * colours of the tables, not the percentages at which alerts are sent.
 */
export const NEAR_ALLOCATION = 80;

/** 'over', 'near' or '' for a member's period usage of their allocation. */
export const allocationState = (member) => {
  if (member?.allocation === null || member?.allocation === undefined) return '';
  if (member.allocation <= 0) return member.spent > 0 ? 'over' : '';
  if (member.member_usage >= 100) return 'over';
  if (member.member_usage >= NEAR_ALLOCATION) return 'near';
  return '';
};

/** One number per day for a by-currency series: the amount when the series has one currency, else null (not drawn). */
export const dailyAmounts = (daily, currency) =>
  (daily || []).map((p) => {
    const keys = Object.keys(p.spent || {});
    if (keys.length === 0) return 0;
    if (currency === null) return null;
    return keys.every((k) => k === currency) ? Number(p.spent[currency] || 0) : null;
  });

/** The one currency of a daily series ('' without spend, null when mixed). */
export const seriesCurrency = (daily) => {
  const all = new Set();
  (daily || []).forEach((p) => Object.keys(p.spent || {}).forEach((k) => all.add(k)));
  if (all.size === 0) return '';
  return all.size === 1 ? [...all][0] : null;
};

/** Chart colors, as the Dashboard's charts; the last is for "other". */
export const SERIES_COLORS = [
  'rgb(53, 162, 235)',
  'rgb(75, 192, 192)',
  'rgb(255, 159, 64)',
  'rgb(153, 102, 255)',
  'rgb(255, 99, 132)',
];
export const OTHER_COLOR = 'rgb(201, 203, 207)';
