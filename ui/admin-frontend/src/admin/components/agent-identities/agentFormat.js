// How the Agents list and the agent detail page show money, spend and last
// seen, so the two never disagree (TAS-118). Amounts are in the period's
// currency (portal/utils/currency, as AppDetails and the project pages show
// them); a period that mixes currencies lists each and shows no share.
import { formatCurrencySpend, formatMoney } from "../../../portal/utils/currency";

/** Whether a spend record's period mixes currencies. */
export const mixedCurrency = (usage) =>
  Boolean(usage?.mixed_currency_spend && Object.keys(usage.mixed_currency_spend).length > 0);

/**
 * An allocation in the period's currency ("$100.00", "EUR 100.00"), or "No
 * limit" when it is not set.
 */
export const money = (v, currency) => (v === null || v === undefined ? "No limit" : formatMoney(Number(v), currency));

/** The share of the allocation spent, " (42%)"; none in a mixed-currency period. */
export const spendPercent = (usage) =>
  !mixedCurrency(usage) && usage?.percentage !== null && usage?.percentage !== undefined
    ? ` (${Math.round(usage.percentage)}%)`
    : "";

/**
 * Spend this period: the amount in its currency, or each currency's amount
 * when the period mixes them ("EUR 2.00, USD 1.00 (mixed currencies)").
 */
export const spendAmount = (usage) =>
  mixedCurrency(usage)
    ? `${formatCurrencySpend(usage.mixed_currency_spend)} (mixed currencies)`
    : formatMoney(Number(usage.current_usage), usage.currency);

/** Last seen: undefined is still loading, null is not in the window. */
export const lastSeenText = (lastSeen, days) =>
  lastSeen === undefined ? "-" : lastSeen ? new Date(lastSeen).toLocaleString() : `Not in the last ${days} days`;
