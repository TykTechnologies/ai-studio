// The logs_from and logs_to deep-link params of the App and LLM pages (a
// spend anomaly's request logs link): RFC 3339 times, logs_to exclusive.
// The proxy log list filters by day, so the window becomes its UTC days
// (start_date and end_date) and the exact window is shown as a note.

const day = (d) => d.toISOString().split("T")[0];

/** { from, to, startDate, endDate } of a valid window, else null. */
export const logWindowFromSearchParams = (sp) => {
  const fromStr = (sp.get("logs_from") || "").trim();
  const toStr = (sp.get("logs_to") || "").trim();
  if (!fromStr || !toStr) return null;
  const from = new Date(fromStr);
  const to = new Date(toStr);
  if (Number.isNaN(from.getTime()) || Number.isNaN(to.getTime()) || to <= from) return null;
  return { from, to, startDate: day(from), endDate: day(new Date(to.getTime() - 1)) };
};

const hour = (d) => d.toISOString().slice(0, 16).replace("T", " ");

/** "Spend anomaly window: 2026-03-10 13:00 to 14:00 UTC. ..." */
export const formatLogWindow = (w) => {
  const from = hour(w.from);
  const end = hour(w.to);
  const to = end.slice(0, 10) === from.slice(0, 10) ? end.slice(11) : end;
  return `Spend anomaly window: ${from} to ${to} UTC. The logs below cover the whole of those days.`;
};
