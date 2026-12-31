const HOUR = 60 * 60 * 1000;

/**
 * The App page showing one request's proxy log. The page shows the last 30
 * days unless the link says otherwise, so it also names the hours around time.
 */
export const requestLogPath = (appId, requestId, time) => {
  const at = new Date(time).getTime();
  const params = new URLSearchParams({
    log_search: requestId,
    logs_from: new Date(at - HOUR).toISOString(),
    logs_to: new Date(at + HOUR).toISOString(),
  });
  return `/admin/apps/${appId}?${params}`;
};
