// Grouping of the Agents list (TAS-118). The server sorts the page by the
// group column (id breaking ties), so a group's rows are adjacent and a
// group that spans pages continues on the next one.

export const GROUP_BY = {
  NONE: "",
  AGENT_TYPE: "agent_type",
  PROJECT: "project_id",
};

export const groupKey = (app, groupBy) => {
  const value = app?.attributes?.[groupBy];
  return value === undefined || value === null ? "" : String(value);
};

/** The label of a row's group: its agent type or its project's name. */
export const groupLabel = (app, groupBy, projectNames = {}) => {
  const key = groupKey(app, groupBy);
  if (groupBy === GROUP_BY.AGENT_TYPE) return key || "No agent type";
  if (groupBy === GROUP_BY.PROJECT) return key ? projectNames[key] || `Project ${key}` : "No project";
  return "";
};

/** The ids of the rows that start a group on this page. */
export const groupStarts = (rows, groupBy) => {
  const starts = new Set();
  if (!groupBy) return starts;
  rows.forEach((row, i) => {
    if (i === 0 || groupKey(row, groupBy) !== groupKey(rows[i - 1], groupBy)) starts.add(row.id);
  });
  return starts;
};

/** The sort the list asks the server for: the group column while grouping, else the table's sort. */
export const listSort = (groupBy, sortParam) => (groupBy ? groupBy : sortParam);
