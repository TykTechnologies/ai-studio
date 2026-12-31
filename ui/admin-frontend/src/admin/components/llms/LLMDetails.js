import GovernedMetadataSummary from "../metadata/GovernedMetadataSummary";
import Section from "../common/Section";
import UsedBySection from "../common/UsedBySection";
import PrivacyLevelChip from "../common/privacy/PrivacyLevelChip";
import BodyNotStored from "../common/BodyNotStored";
import React, { useState, useEffect, useMemo, useCallback, useRef } from "react";
import { useParams, useNavigate, useSearchParams, useLocation } from "react-router-dom";
import { useDebounce } from "use-debounce";
import apiClient from "../../utils/apiClient";
import SearchInput from "../common/SearchInput";
import FailoverCell from "../common/FailoverCell";
import OnBehalfOfCaption from "../common/OnBehalfOfCaption";
import RequestIdCaption from "../common/RequestIdCaption";
import {
  Alert,
  Typography,
  CircularProgress,
  Box,
  Grid,
  Button,
  IconButton,
  Tooltip,
  Link,
  Table,
  TableBody,
  TableContainer,
  TableHead,
  TableRow,
  TableSortLabel,
} from "@mui/material";
import EditIcon from "@mui/icons-material/Edit";
import PriceChangeIcon from "@mui/icons-material/PriceChange";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import ContentCopyIcon from "@mui/icons-material/ContentCopy";
import { CredentialStatusNotice } from "./CredentialStatusIndicator";
import ResourceSigningKeySection, { NATIVE_RESOURCE_VENDORS } from "./ResourceSigningKeySection";
import RateLimitsSection from "./rate-limits/RateLimitsSection";
import { EndpointTokenAuthSummary } from "../token-auth/EndpointTokenAuthSection";
import { rateLimitModelOptions } from "./rate-limits/rateLimitRules";
import FiberManualRecordIcon from "@mui/icons-material/FiberManualRecord";
import DownloadIcon from "@mui/icons-material/Download";
import ExportProxyLogsModal from "../common/ExportProxyLogsModal";
import RemovedByRetention from "../common/RemovedByRetention";
import AgentCaption from "../coding-agents/AgentCaption";
import ProxyLogAgentFilters, { useProxyLogAgentFilters } from "../coding-agents/ProxyLogAgentFilters";
import { useEdition } from "../../context/EditionContext";
import Can from "../rbac/Can";
import { usePermissions } from "../../context/PermissionsContext";
import { P } from "../../rbac/permissions";
import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Title,
  Tooltip as ChartTooltip,
  Legend,
  TimeScale,
} from "chart.js";
import { Line } from "react-chartjs-2";
import "chartjs-adapter-date-fns";
import DateRangePicker from "../../components/common/DateRangePicker";
import { formatLogWindow, logWindowFromSearchParams } from "../../utils/logWindowParams";
import PaginationControls from "../common/PaginationControls";
import usePagination from "../../hooks/usePagination";
import {
  TitleBox,
  ContentBox,
  FieldLabel,
  FieldValue,
  PrimaryButton,
  StyledTableCell,
  StyledTableHeaderCell,
  StyledTableRow,
  SecondaryLinkButton
} from "../../styles/sharedStyles";
import { getVendorName, getVendorLogo } from "../../utils/vendorLogos";
import Chip from "@mui/material/Chip";
import { useTheme } from "@mui/material/styles";
import { budgetLabel, formatBudgetDisplay } from "../../utils/budgetFormatter";
import {
  tokenChartOptions,
  costChartOptions,
  buildTokenChartData,
  buildCostChartData,
} from "./usageCharts";
import {
  sortUsageRows,
  nextSortConfig,
  formatUsageTime,
  formatTokens,
  formatCost,
  modelDetailPath,
} from "../../utils/modelUsage";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";
import PerformanceSection, { llmPerformanceParams } from "../performance/PerformanceSection";
import usePercentile from "../performance/usePercentile";
import { MetricValue } from "../performance/PerformanceParts";
import { METRICS, PERFORMANCE_ANCHOR, formatLatency, formatRate } from "../performance/performanceFormat";

// PROXY_LOGS_ANCHOR is the id of the Proxy Logs section ("View slowest
// requests" scrolls to it).
const PROXY_LOGS_ANCHOR = "proxy-logs";

export const PROXY_LOG_LATENCY_TOOLTIP =
  "End-to-end latency of the attempt's chat record, and TTFT for streamed requests. " +
  "\u201c\u2013\u201d means no latency was measured: the attempt has no chat record (a failed failover attempt or a refusal), " +
  "or its record has no timing. It is not zero, and it sorts last.";

// ProxyLogLatency is a proxy log row's latency: end-to-end, with TTFT
// below for a stream; "–" without a measured latency (never a zero).
export const ProxyLogLatency = ({ attributes }) => {
  const latency = attributes?.latency_ms;
  if (latency === null || latency === undefined) {
    return (
      <Tooltip title="No measured latency: no chat record for this attempt (a failed failover attempt or a refusal), or a record without a timing">
        <span>–</span>
      </Tooltip>
    );
  }
  return (
    <>
      {formatLatency(latency)}
      {attributes.ttft_ms !== null && attributes.ttft_ms !== undefined && (
        <div style={{ fontSize: "0.85em", color: "gray" }}>TTFT {formatLatency(attributes.ttft_ms)}</div>
      )}
    </>
  );
};

// Column types drive sort behaviour for the "Models in use" table.
const MODEL_COLUMN_TYPES = {
  model: "string",
  requestCount: "number",
  appCount: "number",
  lastUsed: "date",
  totalCost: "number",
  promptTokens: "number",
  responseTokens: "number",
  // Performance at the selected percentile (null sorts last).
  ttft: "metric",
  outputSpeed: "metric",
  endToEnd: "metric",
  errorRate: "metric",
};

// withModelPerformance adds each model's performance (GET
// /llms/:id/performance/models) to its "Models in use" row: the {value, n}
// metrics and their values for sorting.
export const withModelPerformance = (rows, perfModels) => {
  const byModel = {};
  (perfModels || []).forEach((m) => {
    byModel[m.model || ""] = m;
  });
  return (rows || []).map((row) => {
    const p = byModel[row.model];
    const m = p?.metrics || {};
    return {
      ...row,
      perf: p || null,
      ttft: m.ttft?.value ?? null,
      outputSpeed: m.output_speed?.value ?? null,
      endToEnd: m.end_to_end?.value ?? null,
      errorRate: p?.error_rate ?? null,
    };
  });
};

const ExpandableMessage = ({ message, isCode = false }) => {
  const [expanded, setExpanded] = useState(false);

  const truncate = (str, n) => {
    return str.length > n ? str.substr(0, n - 1) + "..." : str;
  };

  const formatMessage = (msg) => {
    try {
      const parsed = JSON.parse(msg);
      return JSON.stringify(parsed, null, 2);
    } catch (e) {
      return msg;
    }
  };

  const displayMessage = expanded
    ? formatMessage(message)
    : truncate(message, 150);

  return (
    <Box>
      <Typography
        component={isCode ? "code" : "pre"}
        style={{
          whiteSpace: "pre-wrap",
          wordBreak: "break-word",
          backgroundColor: isCode ? "#f5f5f5" : "transparent",
          padding: isCode ? "8px" : "0",
          borderRadius: isCode ? "4px" : "0",
          fontFamily: isCode ? "monospace" : "inherit",
        }}
      >
        {displayMessage}
      </Typography>
      {message.length > 150 && (
        <Button onClick={() => setExpanded(!expanded)}>
          {expanded ? "Collapse" : "Expand"}
        </Button>
      )}
    </Box>
  );
};

ChartJS.register(
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Title,
  ChartTooltip,
  Legend,
  TimeScale,
);

const LLMDetails = () => {
  const { isEnterprise } = useEdition();
  const [llm, setLLM] = useState(null);
  const [loading, setLoading] = useState(true);
  const [copySuccess, setCopySuccess] = useState("");
  const [toggleError, setToggleError] = useState("");
  const [toggling, setToggling] = useState(false);
  const [vendorUsageData, setVendorUsageData] = useState(null);
  const [budgetUsageData, setBudgetUsageData] = useState(null);
  const [vendorModelCostData, setVendorModelCostData] = useState([]);
  const [modelSort, setModelSort] = useState({ field: "lastUsed", direction: "desc" });
  const [percentile, setPercentile] = usePercentile();
  const { can, canIn } = usePermissions();
  // The latency column, its sort and "View slowest requests" (TAS-135) are
  // for users who can read proxy logs; the API refuses the rest.
  const canReadProxyLogs = can(P.PROXY_LOGS_READ);
  // Proxy Logs order: "time" (newest first) or "latency" (slowest first).
  const [proxyLogSort, setProxyLogSort] = useState("time");
  const [modelPerformance, setModelPerformance] = useState([]);
  const [modelPerformanceError, setModelPerformanceError] = useState(false);
  const [proxyLogs, setProxyLogs] = useState(null); // null: not known
  // id -> name for the LLMs referenced by the failover waterfall, so the
  // detail view can name a fallback instead of printing its numeric id.
  const [llmNames, setLLMNames] = useState({});
  const [isTableExpanded, setIsTableExpanded] = useState(false);
  const [exportModalOpen, setExportModalOpen] = useState(false);
  // ?logs_from=&logs_to= opens the logs on a spend anomaly's window.
  const [searchParams] = useSearchParams();
  const [logWindow] = useState(() => logWindowFromSearchParams(searchParams));
  const [startDate, setStartDate] = useState(
    () =>
      logWindow?.startDate ||
      new Date(new Date().getTime() - 30 * 24 * 60 * 60 * 1000)
        .toISOString()
        .split("T")[0],
  );
  const [endDate, setEndDate] = useState(
    () => logWindow?.endDate || new Date().toISOString().split("T")[0],
  );
  const [proxyLogSearchTerm, setProxyLogSearchTerm] = useState("");
  const [debouncedProxyLogSearch] = useDebounce(proxyLogSearchTerm, 500);
  const { filters: agentFilters, setFilters: setAgentFilters, params: agentParams } = useProxyLogAgentFilters();
  const isFirstSearchRender = useRef(true);
  const { id } = useParams();
  const navigate = useNavigate();

  const {
    page,
    pageSize,
    totalPages,
    handlePageChange,
    handlePageSizeChange,
    updatePaginationData,
  } = usePagination();

  const apiEndpointPlaceholder = "API Endpoint not set";
  const apiKeyPlaceholder = "API Key not set";
  const theme = useTheme();

  const handleProxyLogSearch = useCallback((value) => {
    setProxyLogSearchTerm(value);
  }, []);

  // Define fetchProxyLogs before the useEffect that uses it
  const fetchProxyLogs = useCallback(async () => {
    // Without proxy-logs:read the API answers 403: don't ask.
    if (!canReadProxyLogs) return;
    // An empty list says nothing about the new filters until they are answered.
    setProxyLogs((logs) => (logs?.length ? logs : null));
    try {
      const params = {
        start_date: startDate,
        end_date: endDate,
        llm_id: id,
        page,
        page_size: pageSize,
        ...agentParams,
      };

      // Only include search param if 2+ characters entered
      if (debouncedProxyLogSearch && debouncedProxyLogSearch.length >= 2) {
        params.search = debouncedProxyLogSearch;
      }
      if (proxyLogSort === "latency") params.sort = "latency";

      const response = await apiClient.get(`/analytics/proxy-logs-for-llm`, { params });
      setProxyLogs(response.data.data);
      updatePaginationData(
        response.data.meta.total_count,
        response.data.meta.total_pages,
      );
    } catch (error) {
      console.error("Error fetching proxy logs", error);
      setProxyLogs(null);
    }
  }, [startDate, endDate, id, page, pageSize, debouncedProxyLogSearch, agentParams, proxyLogSort, updatePaginationData, canReadProxyLogs]);

  useEffect(() => {
    fetchLLMDetails();
  }, [id]);

  useEffect(() => {
    if (llm) {
      fetchVendorUsage();
      fetchVendorModelCost();

      // Initialize budget usage with 0 if no monthly budget (null = no limit)
      if (llm.attributes.monthly_budget === null || llm.attributes.monthly_budget === undefined) {
        setBudgetUsageData({
          current_usage: 0,
          percentage: 0,
          start_date: llm.attributes.budget_start_date || startDate,
        });
      }
    }
  }, [llm, startDate, endDate]);

  // Separate effect for proxy logs to handle pagination and search independently
  useEffect(() => {
    if (llm) {
      fetchProxyLogs();
    }
  }, [llm, fetchProxyLogs]);

  // Reset to page 1 when the proxy log search or filters change (but not on initial render)
  useEffect(() => {
    if (isFirstSearchRender.current) {
      isFirstSearchRender.current = false;
      return;
    }
    handlePageChange(1);
  }, [debouncedProxyLogSearch, agentParams, handlePageChange]);

  const fetchVendorModelCost = async () => {
    try {
      const response = await apiClient.get("/analytics/total-cost-per-vendor-and-model", {
        params: {
          start_date: startDate,
          end_date: endDate,
          llm_id: id
        },
      });
      setVendorModelCostData(response.data);
    } catch (error) {
      console.error("Error fetching vendor model cost data", error);
    }
  };

  // Per-model performance for the "Models in use" columns; follows the
  // range and the percentile selector.
  useEffect(() => {
    if (!llm) return undefined;
    let live = true;
    apiClient
      .get(`/llms/${id}/performance/models`, { params: llmPerformanceParams({ startDate, endDate, percentile }) })
      .then((r) => {
        if (!live) return;
        setModelPerformance(r.data?.data?.models || []);
        setModelPerformanceError(false);
      })
      .catch(() => {
        if (!live) return;
        setModelPerformance([]);
        setModelPerformanceError(true);
      });
    return () => {
      live = false;
    };
  }, [llm, id, startDate, endDate, percentile]);

  // /admin/llms/:id#performance (the Dashboard's Model performance panel,
  // router targets) opens the page on its Performance section once the
  // provider has loaded.
  const { hash } = useLocation();
  const hasLLM = Boolean(llm);
  useEffect(() => {
    if (!hasLLM || hash !== `#${PERFORMANCE_ANCHOR}`) return;
    document.getElementById(PERFORMANCE_ANCHOR)?.scrollIntoView?.({ block: "start" });
  }, [hasLLM, hash]);

  // "View slowest requests" (Performance section): Proxy Logs on the
  // section's range, slowest first, from the first page.
  const viewSlowestRequests = ({ startDate: from, endDate: to }) => {
    if (from) setStartDate(from);
    if (to) setEndDate(to);
    setProxyLogSort("latency");
    handlePageChange(1);
    document.getElementById(PROXY_LOGS_ANCHOR)?.scrollIntoView?.({ block: "start" });
  };
  const toggleProxyLogSort = () => {
    setProxyLogSort((s) => (s === "latency" ? "time" : "latency"));
    handlePageChange(1);
  };

  const toggleTableExpansion = () => {
    setIsTableExpanded(!isTableExpanded);
  };

  const fetchLLMDetails = async () => {
    try {
      const response = await apiClient.get(`/llms/${id}`);
      setLLM(response.data.data);
      setLoading(false);
      fetchFailoverNames(response.data.data);
    } catch (error) {
      console.error("Error fetching LLM details", error);
      setLoading(false);
    }
  };

  // Activate/deactivate are publish-gated endpoints (llms:publish), separate
  // from the write-gated edit form, so a publish-only role can flip the
  // switch from here.
  const handleToggleActive = async () => {
    const activating = !llm?.attributes?.active;
    setToggling(true);
    setToggleError("");
    try {
      await apiClient.post(`/llms/${id}/${activating ? "activate" : "deactivate"}`);
      await fetchLLMDetails();
    } catch (error) {
      console.error("Error toggling LLM active state", error);
      setToggleError(`Failed to ${activating ? "activate" : "deactivate"} the model provider`);
    } finally {
      setToggling(false);
    }
  };

  // Resolve the names of the LLMs in the failover waterfall. Best effort:
  // on any failure the view falls back to "LLM #id".
  const fetchFailoverNames = async (detail) => {
    const targets = detail?.attributes?.failover?.targets || [];
    if (targets.length === 0) {
      return;
    }
    try {
      const response = await apiClient.get(`/llms`, { params: { all: true } });
      const names = {};
      (response.data?.data || []).forEach((entry) => {
        names[Number(entry.id)] = entry.attributes?.name;
      });
      setLLMNames(names);
    } catch (error) {
      console.error("Error fetching LLM names for failover", error);
    }
  };

  const fetchVendorUsage = async () => {
    try {
      const [usageResponse, budgetResponse] = await Promise.all([
        apiClient.get(`/analytics/usage`, {
          params: {
            start_date: startDate,
            end_date: endDate,
            vendor: llm.attributes.vendor,
            llm_id: llm.id,
          },
        }),
        apiClient.get(`/analytics/budget-usage`, {
          params: {
            start_date: startDate,
            end_date: endDate,
            llm_id: llm.id
          },
        })
      ]);

      setVendorUsageData(usageResponse.data);

      // Find the budget usage data for this LLM: its spend and percentage
      // over the period enforcement uses (period_end is the next period's
      // start).
      const llmBudgetData = (budgetResponse.data || []).find(item =>
        item.entity_type === "LLM" && String(item.entity_id) === String(llm.id)
      );

      if (llmBudgetData) {
        setBudgetUsageData({
          current_usage: llmBudgetData.spent,
          percentage: llmBudgetData.usage,
          total_cost: llmBudgetData.totalCost,
          start_date: llmBudgetData.budgetStartDate || llm.attributes.budget_start_date || startDate,
          period_start: llmBudgetData.period_start,
          period_end: llmBudgetData.period_end,
          currency: llmBudgetData.currency,
        });
      } else if (llm.attributes.monthly_budget > 0) {
        // Fallback to calculating from vendor usage if budget data is not found
        const totalCost = usageResponse.data.cost?.reduce((sum, cost) => sum + cost, 0) || 0;
        setBudgetUsageData({
          current_usage: totalCost,
          percentage: (totalCost / llm.attributes.monthly_budget) * 100,
          total_cost: totalCost,
          start_date: llm.attributes.budget_start_date || startDate,
        });
      }
    } catch (error) {
      console.error("Error fetching usage data", error);
    }
  };

  const copyToClipboard = (text, field) => {
    navigator.clipboard.writeText(text).then(
      () => {
        setCopySuccess(`${field} copied!`);
        setTimeout(() => setCopySuccess(""), 2000);
      },
      (err) => {
        console.error("Could not copy text: ", err);
      },
    );
  };

  const tokenChartData = useMemo(() => buildTokenChartData(vendorUsageData), [vendorUsageData]);
  const costChartData = useMemo(() => buildCostChartData(vendorUsageData), [vendorUsageData]);

  const sortedModelRows = useMemo(
    () => sortUsageRows(withModelPerformance(vendorModelCostData, modelPerformance), modelSort, MODEL_COLUMN_TYPES),
    [vendorModelCostData, modelPerformance, modelSort],
  );

  const handleModelSort = (field) => {
    setModelSort((current) => nextSortConfig(current, field, MODEL_COLUMN_TYPES));
  };

  const modelSortLabel = (field, label, align = "left", tooltip) => (
    <StyledTableHeaderCell align={align} sortDirection={modelSort.field === field ? modelSort.direction : false}>
      <Tooltip title={tooltip || ""} disableHoverListener={!tooltip}>
        <TableSortLabel
          active={modelSort.field === field}
          direction={modelSort.field === field ? modelSort.direction : "desc"}
          onClick={() => handleModelSort(field)}
        >
          {label}
        </TableSortLabel>
      </Tooltip>
    </StyledTableHeaderCell>
  );

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(llm);

  if (loading) return <CircularProgress />;
  if (!llm) return <Typography>Model provider not found</Typography>;

  // Deactivate/Activate and Edit, shown in the header and again at the foot
  // of the page, as on the App details page.
  const actionButtons = (
    <>
      <Can permission={P.LLMS_PUBLISH} workspaceId={llm.attributes.workspace_id}>
        <ManagedLock locked={managedLocked} managedBy={managedBy}>
          <PrimaryButton
            variant="outlined"
            onClick={handleToggleActive}
            disabled={toggling}
          >
            {llm.attributes.active ? "Deactivate model provider" : "Activate model provider"}
          </PrimaryButton>
        </ManagedLock>
      </Can>
      <Can permission={P.LLMS_WRITE} workspaceId={llm.attributes.workspace_id}>
        <ManagedLock locked={managedLocked} managedBy={managedBy}>
          <PrimaryButton
            variant="contained"
            startIcon={<EditIcon />}
            onClick={() => navigate(`/admin/llms/edit/${id}`)}
          >
            Edit model provider
          </PrimaryButton>
        </ManagedLock>
      </Can>
    </>
  );

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          Model provider details
          <ManagedBadge managedBy={managedBy} />
        </Typography>
        <Box
          sx={{ display: "flex", alignItems: "center", justifyContent: "flex-end", flexWrap: "wrap", gap: 2 }}
          data-testid="llm-details-header-actions"
        >
          <SecondaryLinkButton
            startIcon={<ArrowBackIcon />}
            onClick={() => navigate("/admin/llms")}
            color="inherit"
          >
            Back to model providers
          </SecondaryLinkButton>
          {actionButtons}
        </Box>
      </TitleBox>
      <ContentBox>
        {toggleError && (
          <Typography color="error.main" sx={{ mb: 2 }}>
            {toggleError}
          </Typography>
        )}
        <Section title="Token Usage">
          <Box height={300} mb={4}>
            <Line options={tokenChartOptions} data={tokenChartData} />
          </Box>
        </Section>

        <Section title="Cost">
          <Box height={300} mb={4}>
            <Line options={costChartOptions} data={costChartData} />
          </Box>
          <Box mt={2}>
            <DateRangePicker
              startDate={startDate}
              endDate={endDate}
              onStartDateChange={setStartDate}
              onEndDateChange={setEndDate}
              onUpdate={fetchVendorUsage}
              updateMode="immediate"
            />
          </Box>
        </Section>

        <Section
          id={PERFORMANCE_ANCHOR}
          // Clear of the sticky page header when opened on the anchor.
          sx={{ scrollMarginTop: "calc(var(--studio-header-height, 64px) + 96px)" }}
          title="Performance"
          description="Latency, output speed and errors of this provider's requests in the selected period."
        >
          <PerformanceSection
            llmId={id}
            startDate={startDate}
            endDate={endDate}
            onStartDateChange={setStartDate}
            onEndDateChange={setEndDate}
            percentile={percentile}
            onPercentileChange={setPercentile}
            configPath={canIn(llm.attributes.workspace_id, P.LLMS_WRITE) ? `/admin/llms/edit/${id}` : undefined}
            onViewSlowest={canReadProxyLogs ? viewSlowestRequests : undefined}
          />
        </Section>

        <Section
          title="Models in use"
          description="Every model this provider served in the selected period. Click a model to see which apps are calling it."
          actions={
            <Button
              size="small"
              startIcon={<PriceChangeIcon />}
              onClick={() => navigate("/admin/model-prices")}
            >
              Manage model prices
            </Button>
          }
        >
          {vendorModelCostData.length > 0 ? (
            <>
              {modelPerformanceError && (
                <Typography variant="caption" color="error" display="block" mb={1} data-testid="models-performance-error">
                  The performance columns could not be loaded.
                </Typography>
              )}
              <TableContainer sx={{ overflowX: "auto" }}>
                <Table size="small" data-testid="models-in-use-table">
                  <TableHead>
                    <TableRow>
                      {modelSortLabel("model", "Model")}
                      {modelSortLabel("requestCount", "Requests", "right")}
                      {modelSortLabel("appCount", "Apps", "right")}
                      {modelSortLabel("lastUsed", "Last used", "right")}
                      {modelSortLabel("totalCost", "Total cost", "right")}
                      {modelSortLabel("promptTokens", "Request tokens", "right")}
                      {modelSortLabel("responseTokens", "Response tokens", "right")}
                      {modelSortLabel("ttft", `${METRICS.ttft.short} (p${percentile})`, "right", METRICS.ttft.tooltip)}
                      {modelSortLabel("outputSpeed", `${METRICS.output_speed.short} (p${percentile})`, "right", METRICS.output_speed.tooltip)}
                      {modelSortLabel("endToEnd", `${METRICS.end_to_end.short} (p${percentile})`, "right", METRICS.end_to_end.tooltip)}
                      {modelSortLabel("errorRate", METRICS.error_rate.label, "right", METRICS.error_rate.tooltip)}
                    </TableRow>
                  </TableHead>
                  <TableBody>
                    {sortedModelRows
                      .slice(0, isTableExpanded ? undefined : 5)
                      .map((row) => {
                        const lastUsed = formatUsageTime(row.lastUsed);
                        return (
                          <StyledTableRow key={`${row.vendor || ""}:${row.model}`}>
                            <StyledTableCell>
                              <Link
                                component="button"
                                variant="body2"
                                underline="hover"
                                sx={{ fontFamily: "monospace", textAlign: "left" }}
                                onClick={() => navigate(modelDetailPath(id, row.model))}
                              >
                                {row.model}
                              </Link>
                              {row.modelPriceId && (
                                <Tooltip title="Edit model price">
                                  <IconButton
                                    size="small"
                                    aria-label={`Edit price for ${row.model}`}
                                    onClick={() => navigate(`/admin/model-prices/${row.modelPriceId}`)}
                                    sx={{ ml: 0.5 }}
                                  >
                                    <PriceChangeIcon fontSize="inherit" />
                                  </IconButton>
                                </Tooltip>
                              )}
                            </StyledTableCell>
                            <StyledTableCell align="right">{formatTokens(row.requestCount)}</StyledTableCell>
                            <StyledTableCell align="right">{formatTokens(row.appCount)}</StyledTableCell>
                            <StyledTableCell align="right">
                              <Tooltip title={lastUsed.absolute} placement="top">
                                <span>{lastUsed.relative}</span>
                              </Tooltip>
                              <div style={{ fontSize: "0.85em", color: "gray" }}>{lastUsed.absolute}</div>
                            </StyledTableCell>
                            <StyledTableCell align="right">
                              <div style={{ marginBottom: "4px" }}>{formatCost(row.totalCost)}</div>
                              <div style={{ fontSize: "0.85em", color: "gray" }}>
                                (Prompt: {row.promptCost.toFixed(2)}, CW: {row.cacheWriteCost.toFixed(2)}, CR: {row.cacheReadCost.toFixed(2)}, Resp: {row.responseCost.toFixed(2)})
                              </div>
                            </StyledTableCell>
                            <StyledTableCell align="right">
                              <div style={{ marginBottom: "4px" }}>
                                {formatTokens(row.promptTokens + row.cacheWriteTokens + row.cacheReadTokens)}
                              </div>
                              <div style={{ fontSize: "0.85em", color: "gray" }}>
                                (Prompt: {formatTokens(row.promptTokens)}, CW: {formatTokens(row.cacheWriteTokens)}, CR: {formatTokens(row.cacheReadTokens)})
                              </div>
                            </StyledTableCell>
                            <StyledTableCell align="right">{formatTokens(row.responseTokens)}</StyledTableCell>
                            <StyledTableCell align="right" data-testid="model-ttft">
                              {row.perf ? <MetricValue metric={row.perf.metrics?.ttft} kind="latency" compact /> : "–"}
                            </StyledTableCell>
                            <StyledTableCell align="right" data-testid="model-output-speed">
                              {row.perf ? <MetricValue metric={row.perf.metrics?.output_speed} kind="speed" compact /> : "–"}
                            </StyledTableCell>
                            <StyledTableCell align="right" data-testid="model-end-to-end">
                              {row.perf ? <MetricValue metric={row.perf.metrics?.end_to_end} kind="latency" compact /> : "–"}
                            </StyledTableCell>
                            <StyledTableCell align="right" data-testid="model-error-rate">
                              {formatRate(row.errorRate)}
                            </StyledTableCell>
                          </StyledTableRow>
                        );
                      })}
                  </TableBody>
                </Table>
              </TableContainer>
              {vendorModelCostData.length > 5 && (
                <Box mt={2} textAlign="center">
                  <Button onClick={toggleTableExpansion}>
                    {isTableExpanded ? "Collapse" : `Show all ${vendorModelCostData.length} models`}
                  </Button>
                </Box>
              )}
            </>
          ) : (
            <Box
              display="flex"
              flexDirection="column"
              alignItems="center"
              justifyContent="center"
              height="100%"
              py={4}
            >
              <Typography variant="body1" color="text.secondary">
                No models were called through this provider in the selected period.
              </Typography>
            </Box>
          )}
        </Section>

        <Section title="Model provider description">
          <ExternalIdField externalId={externalId} />
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Active:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>
                <FiberManualRecordIcon
                  sx={{
                    color: llm.attributes.active ? "green" : "red",
                    verticalAlign: "middle",
                    marginRight: 1,
                  }}
                />
                {llm.attributes.active ? "Yes" : "No"}
              </FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Body Logging Disabled:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{llm.attributes.dont_log_bodies ? "Yes" : "No"}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Short Description:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{llm.attributes.short_description}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Vendor:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box sx={{ display: "flex", alignItems: "center" }}>
                <img
                  src={getVendorLogo(llm.attributes.vendor)}
                  alt={getVendorName(llm.attributes.vendor)}
                  style={{
                    width: 24,
                    height: 24,
                    marginRight: 8,
                    objectFit: "contain",
                  }}
                />
                <FieldValue>{getVendorName(llm.attributes.vendor)}</FieldValue>
              </Box>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Privacy Level:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <PrivacyLevelChip score={llm.attributes.privacy_score} />
            </Grid>
            {/* The Community Edition enforces no budget. */}
            {isEnterprise && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>{budgetLabel(llm.attributes.budget_period)}:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <FieldValue>
                    {formatBudgetDisplay({
                      monthlyBudget: llm.attributes.monthly_budget,
                      budgetPeriod: llm.attributes.budget_period,
                      currentUsage: budgetUsageData?.current_usage,
                      percentage: budgetUsageData?.percentage,
                      budgetStartDate: llm.attributes.budget_start_date || budgetUsageData?.start_date,
                      periodStart: budgetUsageData?.period_start,
                      periodEnd: budgetUsageData?.period_end,
                      currency: budgetUsageData?.currency
                    })}
                  </FieldValue>
                </Grid>
              </>
            )}
            {Object.keys(llm.attributes.price_multipliers || {}).length > 0 && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>Price Multipliers:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <FieldValue>
                    {Object.entries(llm.attributes.price_multipliers)
                      .map(([tier, value]) => `${tier} ×${value}`)
                      .join(", ")}
                  </FieldValue>
                </Grid>
              </>
            )}
          </Grid>
        </Section>

        <UsedBySection resourcePath="llms" id={id} objectLabel="Model provider" />

        <Section title="Access Details">
          <Typography variant="body2" color="text.secondary" paragraph>
            Some model providers do not require an API Key for access, or have a default URL
            (for example Anthropic and OpenAI). If you have a model provider that
            is not on the list, but provides an OpenAPI compatible API, you can
            use the compatible vendor setting and override the default URL.
          </Typography>
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>API Endpoint:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box sx={{ display: "flex", alignItems: "center" }}>
                <FieldValue>
                  {llm.attributes.api_endpoint || apiEndpointPlaceholder}
                </FieldValue>
                {llm.attributes.api_endpoint && (
                  <Tooltip title="Copy to clipboard" placement="top">
                    <IconButton
                      onClick={() =>
                        copyToClipboard(
                          llm.attributes.api_endpoint,
                          "API Endpoint",
                        )
                      }
                    >
                      <ContentCopyIcon />
                    </IconButton>
                  </Tooltip>
                )}
              </Box>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>API Key:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box sx={{ display: "flex", alignItems: "center" }}>
                <FieldValue>
                  {llm.attributes.api_key ? "*".repeat(20) : apiKeyPlaceholder}
                </FieldValue>
                {llm.attributes.api_key && (
                  <Tooltip title="Copy to clipboard" placement="top">
                    <IconButton
                      onClick={() =>
                        copyToClipboard(llm.attributes.api_key, "API Key")
                      }
                    >
                      <ContentCopyIcon />
                    </IconButton>
                  </Tooltip>
                )}
              </Box>
              {/* Says whether the key can actually resolve. A provider pointing
                  at an empty bootstrap secret used to render as fully healthy. */}
              <Box sx={{ mt: 1 }}>
                <CredentialStatusNotice
                  status={llm.attributes.credential_status}
                  reference={llm.attributes.credential_ref}
                  origin={llm.attributes.credential_source}
                />
              </Box>
            </Grid>
            {llm.attributes.vendor === "anthropic" && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>Workspace:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <FieldValue>
                    {llm.attributes.vendor_workspace_id || "API key's default workspace"}
                  </FieldValue>
                </Grid>
              </>
            )}
          </Grid>
        </Section>

        {NATIVE_RESOURCE_VENDORS.includes(llm.attributes.vendor) && (
          <ResourceSigningKeySection llmId={id} workspaceId={llm.attributes.workspace_id} />
        )}

        <RateLimitsSection
          llmId={id}
          llmName={llm.attributes.name}
          workspaceId={llm.attributes.workspace_id}
          modelOptions={rateLimitModelOptions(llm.attributes)}
          hasAllowedModels={(llm.attributes.allowed_models || []).length > 0}
        />

        {isEnterprise && (
          <EndpointTokenAuthSummary
            resource="llms"
            id={id}
            permission={P.LLMS_WRITE}
            workspaceId={llm.attributes.workspace_id ?? null}
          />
        )}

        <Section title="Model Configuration">
          <Typography variant="body2" color="text.secondary" paragraph>
            The following model patterns are allowed for this model provider. These patterns
            are used to validate model requests through the API Gateway.
          </Typography>
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Default Model:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>
                {llm.attributes.default_model || "No default model set"}
              </FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Allowed Models:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              {llm.attributes.allowed_models &&
                llm.attributes.allowed_models.length > 0 ? (
                <Box sx={{ display: "flex", flexWrap: "wrap", gap: 1 }}>
                  {llm.attributes.allowed_models.map((model, index) => (
                    <Chip
                      key={index}
                      label={model}
                      color="primary"
                      variant="outlined"
                      sx={{
                        backgroundColor: theme.palette.background.paper,
                        "& .MuiChip-label": {
                          color: theme.palette.text.primary,
                        },
                      }}
                    />
                  ))}
                </Box>
              ) : (
                // An empty list is not a deny-all: it permits everything.
                <FieldValue>All models allowed (no patterns specified)</FieldValue>
              )}
              <Typography
                variant="caption"
                color="text.secondary"
                sx={{ display: "block", mt: 1 }}
              >
                These patterns use regex matching to determine which models are
                allowed, matched anywhere in the model name. For example,
                "gpt-4.*" allows all GPT-4 models — and also matches
                "legacy-gpt-4o". Anchor with ^ and $ to match the whole name.
              </Typography>
            </Grid>
            {llm.attributes.vendor === "bedrock" && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>Selectable Models:</FieldLabel>
                </Grid>
                <Grid item xs={9} data-testid="llm-selectable-models">
                  {llm.attributes.selectable_models?.length ? (
                    <Box sx={{ display: "flex", flexWrap: "wrap", gap: 1 }}>
                      {llm.attributes.selectable_models.map((model) => (
                        <Chip
                          key={model}
                          label={model}
                          color="primary"
                          variant="outlined"
                          sx={{
                            backgroundColor: theme.palette.background.paper,
                            "& .MuiChip-label": {
                              color: theme.palette.text.primary,
                            },
                          }}
                        />
                      ))}
                    </Box>
                  ) : (
                    <FieldValue>None: every request uses the default model</FieldValue>
                  )}
                  <Typography variant="caption" color="text.secondary" sx={{ display: "block", mt: 1 }}>
                    Claude Code's /model picker shows these models for this model provider, and
                    the Anthropic endpoint refuses any other.
                  </Typography>
                </Grid>
              </>
            )}
            <Grid item xs={3}>
              <FieldLabel>Failover:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              {llm.attributes.failover?.targets?.length ? (
                <Box data-testid="llm-failover-waterfall">
                  {llm.attributes.failover.targets.map((t, index) => (
                    <FieldValue key={index}>
                      {index + 1}. {llmNames[t.llm_id] || `Model provider #${t.llm_id}`} &rarr; {t.model}
                    </FieldValue>
                  ))}
                  <Typography variant="caption" color="text.secondary" sx={{ display: "block", mt: 1 }}>
                    Tried in order when this model provider's upstream fails. Apps allowed to
                    use this model provider inherit access to these fallbacks.
                  </Typography>
                </Box>
              ) : (
                <FieldValue>No failover configured</FieldValue>
              )}
            </Grid>
          </Grid>
        </Section>

        <Section title="Portal Display Information">
          <Typography variant="body2" color="text.secondary" paragraph>
            The following settings will be used in the Portal UI that your
            end-users / developers will see when browsing for model providers to use.
          </Typography>
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Logo URL:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box sx={{ display: "flex", alignItems: "center" }}>
                <img
                  src={llm.attributes.logo_url}
                  alt="Model provider logo"
                  style={{
                    width: 50,
                    height: 50,
                    marginRight: 8,
                    objectFit: "contain",
                  }}
                />
                <Box
                  component="a"
                  href={llm.attributes.logo_url}
                  target="_blank"
                  rel="noopener noreferrer"
                  sx={{
                    maxWidth: "300px",
                    overflow: "hidden",
                    textOverflow: "ellipsis",
                    whiteSpace: "nowrap",
                    textDecoration: "none",
                    color: "inherit",
                    "&:hover": {
                      textDecoration: "underline"
                    }
                  }}
                >
                  {llm.attributes.logo_url}
                </Box>
              </Box>
            </Grid>
          </Grid>
        </Section>

        <GovernedMetadataSummary
          objectType="llm"
          values={llm.governed_metadata}
          status={llm.governed_metadata_status}
        />

        <Section
          id={PROXY_LOGS_ANCHOR}
          sx={{ scrollMarginTop: "calc(var(--studio-header-height, 64px) + 96px)" }}
          title="Proxy Logs"
          actions={
            isEnterprise && (
              <Button
                variant="outlined"
                startIcon={<DownloadIcon />}
                onClick={() => setExportModalOpen(true)}
                size="small"
              >
                Export
              </Button>
            )
          }
        >
          {logWindow && (
            <Alert severity="info" sx={{ mb: 2 }}>
              {formatLogWindow(logWindow)}
            </Alert>
          )}
          {canReadProxyLogs && <RemovedByRetention datasets={["proxy_logs"]} from={startDate} sx={{ mb: 2 }} />}
          <Box sx={{ mb: 2, maxWidth: 400 }}>
            <SearchInput
              value={proxyLogSearchTerm}
              onChange={handleProxyLogSearch}
              placeholder="Search request or response..."
            />
          </Box>
          {canReadProxyLogs && <ProxyLogAgentFilters filters={agentFilters} onChange={setAgentFilters} />}
          <TableContainer sx={{ maxWidth: "100%", overflowX: "auto" }}>
            <Table sx={{ tableLayout: "fixed", width: "100%", minWidth: 900 }}>
              <TableHead>
                <TableRow>
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: "15%" }}>
                    Timestamp
                  </StyledTableHeaderCell>
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: "10%" }}>
                    Vendor
                  </StyledTableHeaderCell>
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: "10%" }}>
                    Response Code
                  </StyledTableHeaderCell>
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: "12%" }}>
                    Failover
                  </StyledTableHeaderCell>
                  {canReadProxyLogs && (
                    <StyledTableHeaderCell
                      sx={{ verticalAlign: "top", width: "10%" }}
                      sortDirection={proxyLogSort === "latency" ? "desc" : false}
                    >
                      <Tooltip title={PROXY_LOG_LATENCY_TOOLTIP}>
                        <TableSortLabel
                          active={proxyLogSort === "latency"}
                          direction="desc"
                          onClick={toggleProxyLogSort}
                          data-testid="proxy-log-latency-sort"
                        >
                          Latency
                        </TableSortLabel>
                      </Tooltip>
                    </StyledTableHeaderCell>
                  )}
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: canReadProxyLogs ? "21.5%" : "26.5%" }}>
                    Request
                  </StyledTableHeaderCell>
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: canReadProxyLogs ? "21.5%" : "26.5%" }}>
                    Response
                  </StyledTableHeaderCell>
                </TableRow>
              </TableHead>
            <TableBody>
              {proxyLogs?.length === 0 && debouncedProxyLogSearch ? (
                <TableRow>
                  <StyledTableCell colSpan={canReadProxyLogs ? 7 : 6} align="center">
                    No proxy logs found matching "{debouncedProxyLogSearch}"
                  </StyledTableCell>
                </TableRow>
              ) : proxyLogs?.length === 0 ? (
                <TableRow>
                  <StyledTableCell colSpan={7} align="center">
                    No proxy logs for the selected period and filters.
                  </StyledTableCell>
                </TableRow>
              ) : (
                proxyLogs?.map((log) => (
                  <StyledTableRow key={log.id}>
                    <StyledTableCell sx={{ verticalAlign: "top" }}>
                      {new Date(log.attributes.time_stamp).toLocaleString()}
                      <OnBehalfOfCaption attributes={log.attributes} />
                        <RequestIdCaption attributes={log.attributes} />
                        <AgentCaption attributes={log.attributes} />
                    </StyledTableCell>
                    <StyledTableCell sx={{ verticalAlign: "top" }}>
                      {log.attributes.vendor}
                    </StyledTableCell>
                    <StyledTableCell sx={{ verticalAlign: "top" }}>
                      {log.attributes.response_code}
                    </StyledTableCell>
                    <StyledTableCell sx={{ verticalAlign: "top" }}>
                      <FailoverCell attributes={log.attributes} />
                    </StyledTableCell>
                    {canReadProxyLogs && (
                      <StyledTableCell sx={{ verticalAlign: "top" }} data-testid="proxy-log-latency">
                        <ProxyLogLatency attributes={log.attributes} />
                      </StyledTableCell>
                    )}
                    <StyledTableCell sx={{ verticalAlign: "top", overflow: "hidden" }}>
                      <Box sx={{ overflow: "auto", maxHeight: 200 }}>
                        <pre style={{ margin: 0, whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
                          <code>
                            {log.attributes.request_body ? (
                              <ExpandableMessage message={log.attributes.request_body} />
                            ) : (
                              <BodyNotStored />
                            )}
                          </code>
                        </pre>
                      </Box>
                    </StyledTableCell>
                    <StyledTableCell sx={{ verticalAlign: "top", overflow: "hidden" }}>
                      <Box sx={{ overflow: "auto", maxHeight: 200 }}>
                        <pre style={{ margin: 0, whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
                          <code>
                            {log.attributes.response_body ? (
                              <ExpandableMessage message={log.attributes.response_body} />
                            ) : (
                              <BodyNotStored />
                            )}
                          </code>
                        </pre>
                      </Box>
                    </StyledTableCell>
                  </StyledTableRow>
                ))
              )}
            </TableBody>
            </Table>
          </TableContainer>
          <PaginationControls
            page={page}
            pageSize={pageSize}
            totalPages={totalPages}
            onPageChange={handlePageChange}
            onPageSizeChange={handlePageSizeChange}
          />
        </Section>

        <Box
          mt={4}
          display="flex"
          justifyContent="space-between"
          alignItems="center"
        >
          <Box>
            <Typography color="success.main">{copySuccess}</Typography>
            {toggleError && <Typography color="error.main">{toggleError}</Typography>}
          </Box>
          <Box sx={{ display: "flex", gap: 2 }}>{actionButtons}</Box>
        </Box>
      </ContentBox>

      <ExportProxyLogsModal
        open={exportModalOpen}
        onClose={() => setExportModalOpen(false)}
        sourceType="llm"
        sourceId={parseInt(id)}
        initialStartDate={startDate}
        initialEndDate={endDate}
        initialSearch={debouncedProxyLogSearch}
        agentFiltersActive={Object.keys(agentParams).length > 0}
      />
    </>
  );
};

export default LLMDetails;
