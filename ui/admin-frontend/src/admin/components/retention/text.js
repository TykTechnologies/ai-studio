// Words and times of the data retention page (TAS-108).

export const NAMES = { llm_chat_records: "Chat records", proxy_logs: "Proxy logs", compliance_events: "Compliance events" };

/** The name within a sentence. */
export const nameOf = (dataset) => (NAMES[dataset] || dataset).toLowerCase();

const plural = (n, one, many) => `${Number(n).toLocaleString("en-US")} ${Number(n) === 1 ? one : many}`;
export const daysText = (n) => plural(n, "day", "days");
export const recordsText = (n) => plural(n, "record", "records");

// The purge works with UTC days, so all times are in UTC.
export const utcDate = (time) => new Date(time).toISOString().slice(0, 10);
export const utcTime = (time) => `${new Date(time).toISOString().slice(0, 16).replace("T", " ")} UTC`;

export const NEXT_CHECK = "within about 10 minutes";

/** What a run did: "late" is about records that came after their day had its total. */
export const methodText = (method) => (method === "late" ? "Adding late records to daily totals" : "Deletion");

const OUTCOMES = {
  running: "Running",
  done: "Done",
  stopped: "Not finished, a later check goes on",
  failed: "Failed",
  interrupted: "Interrupted, as AI Studio stopped",
};
export const outcomeText = (outcome) => OUTCOMES[outcome] || outcome;

/**
 * Whether the checks still do what a run did: without a period nothing is deleted,
 * but late records are still added to the daily totals.
 */
export const goesOn = (stored, run) => run.method === "late" || stored.days_in_effect !== null;

/** The warnings that apply to a period of that many days. */
export const warningsFor = (warnings, days) => warnings.filter((w) => w.below_days === 0 || days < w.below_days);

/**
 * Whether the server asks for a confirmation: the period can delete more than the
 * stored one, or is for compliance events.
 */
export const needsConfirmation = (stored, days) =>
  days !== null &&
  (stored.days_in_effect === null || days < stored.retention_days || stored.dataset === "compliance_events");
