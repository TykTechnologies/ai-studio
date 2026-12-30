import BodyNotStored from "../common/BodyNotStored";
import React, { useState, useEffect, useCallback, useRef } from "react";
import Section from "../common/Section";
import UsedBySection from "../common/UsedBySection";
import { useParams, useNavigate, useSearchParams, Link as RouterLink } from "react-router-dom";
import { useDebounce } from "use-debounce";
import apiClient, { appToolAPI } from "../../utils/apiClient"; // Import appToolAPI
import AppMCPUsage from "../mcp-analytics/AppMCPUsage";
import { adminAppPath } from "../mcp-analytics/mcpAnalytics";
import { budgetLabel, formatBudgetDisplay } from "../../utils/budgetFormatter";
import agentService from "../../services/agentService";
import { resetAppBudget } from "../../services/appService";
import { errorDetail } from "../../services/agentIdentityService";
import SearchInput from "../common/SearchInput";
import FailoverCell from "../common/FailoverCell";
import OnBehalfOfCaption from "../common/OnBehalfOfCaption";
import RequestIdCaption from "../common/RequestIdCaption";
import ConfirmationDialog from "../common/ConfirmationDialog";
import AppTeamBudgetRow from "./AppTeamBudgetRow";
import AppGovernanceFlags from "./AppGovernanceFlags";
import { AppTokenClientPanel } from "../token-auth/AppTokenClient";
import AppGuardrails from "./AppGuardrails";
import {
  Alert,
  Typography,
  CircularProgress,
  Box,
  Grid,
  Button,
  Chip,
  Table,
  TableBody,
  TableContainer,
  TableHead,
  TableRow,
  Snackbar,
  List,
  ListItem,
  ListItemText,
} from "@mui/material";
import WarningIcon from "@mui/icons-material/Warning";
import EditIcon from "@mui/icons-material/Edit";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import { Line } from "react-chartjs-2";
import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Title,
  Tooltip,
  Legend,
  TimeScale,
} from "chart.js";
import "chartjs-adapter-date-fns";
import {
  PrimaryOutlineButton,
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
import DateRangePicker from "../common/DateRangePicker";
import { formatLogWindow, logWindowFromSearchParams } from "../../utils/logWindowParams";
import PaginationControls from "../common/PaginationControls";
import usePagination from "../../hooks/usePagination";
import ContentCopyIcon from "@mui/icons-material/ContentCopy";
import IconButton from "@mui/material/IconButton";
import DownloadIcon from "@mui/icons-material/Download";
import ExportProxyLogsModal from "../common/ExportProxyLogsModal";
import AgentCaption from "../coding-agents/AgentCaption";
import ProxyLogAgentFilters, { useProxyLogAgentFilters } from "../coding-agents/ProxyLogAgentFilters";
import { useEdition } from "../../context/EditionContext";
import { agentStatusOf, awaitsTokenApproval, getAppStatus, isStoppedAgent, isWaitingProjectAgent, mayApproveKey } from "../../../utils/appStatus";
import Can from "../rbac/Can";
import { P } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import NotFound from "../../pages/NotFound";
import { useWorkspaceAccess } from "../workspaces/workspaceFields";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";
import { ManagedByProjectBanner, isMemberApp } from "./AppProject";

ChartJS.register(
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  Title,
  Tooltip,
  Legend,
  TimeScale,
);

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

const followsProject = (attributes) =>
  attributes?.agent_status === "suspended" && isMemberApp(attributes) && Boolean(attributes.project_id);

const stoppedAgentText = (attributes) => {
  if (attributes.agent_status === "revoked") {
    return "This agent is revoked, which is final. Its key stays off.";
  }
  if (followsProject(attributes)) {
    return "This agent is suspended, so its key stays off. It belongs to a project and is reactivated there.";
  }
  return "This agent is suspended. Its key stays off at least until the agent is reactivated.";
};

const AppDetails = () => {
  const { isEnterprise } = useEdition();
  // Actions are checked in the App's Workspace (Workspaces E4).
  const { canOn } = useWorkspaceAccess();
  // Analytics and proxy logs are global: someone with only a Workspace role
  // does not hold them, so the calls are skipped and the sections hidden.
  const { can } = usePermissions();
  const canReadAnalytics = can(P.ANALYTICS_READ);
  const canReadProxyLogs = can(P.PROXY_LOGS_READ);
  const [app, setApp] = useState(null);
  const [credential, setCredential] = useState(null);
  // Whether the OAuth client section offers to approve the App; null while it loads.
  const [approvalShown, setApprovalShown] = useState(null);
  const [user, setUser] = useState(null);
  const [llms, setLLMs] = useState([]);
  const [datasources, setDatasources] = useState([]);
  const [tools, setTools] = useState([]); // Added state for tools
  const [agents, setAgents] = useState([]); // Added state for agents
  const [pluginResources, setPluginResources] = useState([]); // Plugin resource associations
  const [loading, setLoading] = useState(true);
  // An App in another Workspace (or deleted) answers 404: the page shows the
  // standard not-found panel.
  const [notFound, setNotFound] = useState(false);
  const [agentsLoading, setAgentsLoading] = useState(false);
  const [tokenUsageAndCostData, setTokenUsageAndCostData] = useState(null);
  const [budgetUsageData, setBudgetUsageData] = useState(null);
  const [appInteractionsData, setAppInteractionsData] = useState(null);
  const [proxyLogs, setProxyLogs] = useState(null); // null: not known
  const [exportModalOpen, setExportModalOpen] = useState(false);
  // ?log_search= opens the logs on one request (the Compliance page links a
  // guardrail event's request id here); ?logs_from=&logs_to= on a spend
  // anomaly's window. Both together open the logs on a request of those days.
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
  const [proxyLogSearchTerm, setProxyLogSearchTerm] = useState(() => searchParams.get("log_search") || "");
  const [debouncedProxyLogSearch] = useDebounce(proxyLogSearchTerm, 500);
  const { filters: agentFilters, setFilters: setAgentFilters, params: agentParams } = useProxyLogAgentFilters();
  const isFirstSearchRender = useRef(true);
  const { id } = useParams();
  const navigate = useNavigate();
  const [snackbar, setSnackbar] = useState({
    open: false,
    message: "",
    severity: "success",
  });
  const [resetBudgetDialogOpen, setResetBudgetDialogOpen] = useState(false);
  const [resetBudgetSuccessDialogOpen, setResetBudgetSuccessDialogOpen] = useState(false);

  const {
    page,
    pageSize,
    totalPages,
    handlePageChange,
    handlePageSizeChange,
    updatePaginationData,
  } = usePagination();

  const handleProxyLogSearch = useCallback((value) => {
    setProxyLogSearchTerm(value);
  }, []);

  // Define fetchProxyLogs before the useEffect that uses it
  const fetchProxyLogs = useCallback(async () => {
    if (!canReadProxyLogs) return;
    // An empty list says nothing about the new filters until they are answered.
    setProxyLogs((logs) => (logs?.length ? logs : null));
    try {
      const params = {
        start_date: startDate,
        end_date: endDate,
        app_id: id,
        page,
        page_size: pageSize,
        ...agentParams,
      };

      // Only include search param if 2+ characters entered
      if (debouncedProxyLogSearch && debouncedProxyLogSearch.length >= 2) {
        params.search = debouncedProxyLogSearch;
      }

      const response = await apiClient.get(`/analytics/proxy-logs-for-app`, { params });
      setProxyLogs(response.data.data || []);
      updatePaginationData(
        response.data.meta?.total_count || 0,
        response.data.meta?.total_pages || 0,
      );
    } catch (error) {
      console.error("Error fetching proxy logs", error);
      setProxyLogs(null);
    }
  }, [startDate, endDate, id, page, pageSize, debouncedProxyLogSearch, agentParams, updatePaginationData, canReadProxyLogs]);

  const fetchAppDetails = useCallback(async () => {
    setLoading(true);
    try {
      const response = await apiClient.get(`/apps/${id}`);
      const appData = response.data.data;
      setApp(appData);

      if (appData.attributes.credential_id) {
        fetchCredential(appData.attributes.credential_id);
      }

      fetchUser(appData.attributes.user_id);
      
      // Use the tools from the app response directly if available
      if (appData.attributes.tools && Array.isArray(appData.attributes.tools)) {
        setTools(appData.attributes.tools);
      } else {
        // Fallback to fetching tools separately if not in the main app response
        fetchAppTools(id);
      }
      
      // Assuming LLM and Datasource IDs are still part of the main app response
      // and you have separate functions to fetch their details by IDs.
      // If LLM/Datasource details are now part of AppResponse.Attributes like Tools, adjust accordingly.
      if (appData.attributes.llm_ids && Array.isArray(appData.attributes.llm_ids)) {
         fetchLLMsDetails(appData.attributes.llm_ids);
      } else if (appData.attributes.llms && Array.isArray(appData.attributes.llms)) {
         setLLMs(appData.attributes.llms); // If full LLM objects are now in AppResponse
      }

      if (appData.attributes.datasource_ids && Array.isArray(appData.attributes.datasource_ids)) {
        fetchDatasourcesDetails(appData.attributes.datasource_ids);
      } else if (appData.attributes.datasources && Array.isArray(appData.attributes.datasources)) {
        setDatasources(appData.attributes.datasources); // If full Datasource objects are now in AppResponse
      }

      // Fetch plugin resource associations for this app
      if (appData.attributes.plugin_resources && Array.isArray(appData.attributes.plugin_resources)) {
        setPluginResources(appData.attributes.plugin_resources);
      } else {
        // Fetch from dedicated endpoint
        try {
          const prResp = await apiClient.get(`/apps/${id}/plugin-resources`);
          setPluginResources(prResp.data?.data || []);
        } catch {
          // Plugin resources may not be available
        }
      }

    } catch (error) {
      console.error("Error fetching app details", error);
      if (error?.response?.status === 404) {
        setNotFound(true);
        return;
      }
      setSnackbar({ open: true, message: "Failed to load app details.", severity: "error" });
    } finally {
      setLoading(false);
    }
  }, [id]); // Removed fetchAppTools from here as it's called conditionally

  const fetchAppTools = useCallback(async (appId) => {
    try {
      const response = await appToolAPI.getAppTools(appId);
      setTools(response.data.data || []); // Assuming response.data.data is the array of tools
    } catch (error) {
      console.error("Error fetching app tools", error);
      setSnackbar({ open: true, message: "Failed to load tools for the app.", severity: "error" });
      setTools([]); // Set to empty array on error
    }
  }, []);
  
  // Adjust fetchLLMs and fetchDatasources if they now expect full objects or just IDs
  const fetchLLMsDetails = async (llmIds) => {
    if (!llmIds || llmIds.length === 0) {
        setLLMs([]);
        return;
    }
    try {
      const llmPromises = llmIds.map((llmId) => apiClient.get(`/llms/${llmId}`));
      const llmResponses = await Promise.all(llmPromises);
      setLLMs(llmResponses.map((response) => response.data.data));
    } catch (error) {
      console.error("Error fetching LLMs", error);
      setLLMs([]);
    }
  };

  const fetchDatasourcesDetails = async (datasourceIds) => {
    if (!datasourceIds || datasourceIds.length === 0) {
        setDatasources([]);
        return;
    }
    try {
      const datasourcePromises = datasourceIds.map((dsId) =>
        apiClient.get(`/datasources/${dsId}`),
      );
      const datasourceResponses = await Promise.all(datasourcePromises);
      setDatasources(datasourceResponses.map((response) => response.data.data));
    } catch (error) {
      console.error("Error fetching datasources", error);
      setDatasources([]);
    }
  };

  const fetchAgents = useCallback(async (appId) => {
    setAgentsLoading(true);
    try {
      const result = await agentService.listAgents(1, 100);
      const appAgents = result.data.filter(agent => agent.appId === parseInt(appId));
      setAgents(appAgents);
    } catch (error) {
      console.error("Error fetching agents", error);
      setAgents([]);
    } finally {
      setAgentsLoading(false);
    }
  }, []);


  useEffect(() => {
    fetchAppDetails();
    fetchTokenUsageAndCost();
    fetchAgents(id);
  }, [id, startDate, endDate, fetchAppDetails, fetchAgents]);

  // Separate effect for proxy logs to handle pagination and search independently
  useEffect(() => {
    fetchProxyLogs();
  }, [fetchProxyLogs]);

  // Reset to page 1 when the proxy log search or filters change (but not on initial render)
  useEffect(() => {
    if (isFirstSearchRender.current) {
      isFirstSearchRender.current = false;
      return;
    }
    handlePageChange(1);
  }, [debouncedProxyLogSearch, agentParams, handlePageChange]);


  const handleCloseSnackbar = (event, reason) => {
    if (reason === "clickaway") {
      return;
    }
    setSnackbar({ ...snackbar, open: false });
  };

  const handleCopyToClipboard = async (text, fieldName) => {
    try {
      await navigator.clipboard.writeText(text);
      setSnackbar({
        open: true,
        message: `${fieldName} copied to clipboard`,
        severity: "success",
      });
    } catch (err) {
      setSnackbar({
        open: true,
        message: `Failed to copy ${fieldName}`,
        severity: "error",
      });
    }
  };

  const handleApproveApp = async () => {
    try {
      const credentialInput = {
        data: {
          type: "credentials",
          attributes: {
            active: true,
          },
        },
      };

      await apiClient.patch(`/credentials/${credential.id}`, credentialInput);

      setCredential((prevState) => ({
        ...prevState,
        attributes: {
          ...prevState.attributes,
          active: true,
        },
      }));

      setSnackbar({
        open: true,
        message: "App approved successfully",
        severity: "success",
      });
    } catch (error) {
      console.error("Error approving app", error);
      setSnackbar({
        open: true,
        message: errorDetail(error, "Failed to approve app. Please try again."),
        severity: "error",
      });
    }
  };

  const handleResetBudget = async () => {
    try {
      await resetAppBudget(id);
      setResetBudgetDialogOpen(false);

      // Refresh the budget data and app details
      fetchTokenUsageAndCost();
      fetchAppDetails();

      // Show success dialog prompting user to update edge configurations
      setResetBudgetSuccessDialogOpen(true);
    } catch (error) {
      console.error("Error resetting budget", error);
      setSnackbar({
        open: true,
        message: error.message || "Failed to reset budget. Please try again.",
        severity: "error",
      });
    }
  };

  const fetchTokenUsageAndCost = async () => {
    if (!canReadAnalytics) return;
    try {
      const [usageResponse, budgetResponse, interactionsResponse] = await Promise.all([
        apiClient.get(`/analytics/usage`, {
          params: { start_date: startDate, end_date: endDate, app_id: id },
        }),
        apiClient.get(`/analytics/budget-usage-for-app`, {
          params: { app_id: id },
        }),
        apiClient.get(`/analytics/app-interactions-over-time`, {
          params: { start_date: startDate, end_date: endDate, app_id: id },
        }),
      ]);
      setTokenUsageAndCostData(usageResponse.data);
      setBudgetUsageData(budgetResponse.data);
      setAppInteractionsData(interactionsResponse.data);
    } catch (error) {
      console.error("Error fetching usage and budget data", error);
    }
  };

  const fetchCredential = async (credentialId) => {
    try {
      const response = await apiClient.get(`/credentials/${credentialId}`);
      setCredential(response.data.data);
    } catch (error) {
      console.error("Error fetching credential", error);
    }
  };

  const fetchUser = async (userId) => {
    try {
      const response = await apiClient.get(`/users/${userId}`);
      setUser(response.data.data);
    } catch (error) {
      // 404: the owner is not someone this caller may see (a user outside
      // their Workspaces). Shown as a neutral placeholder, not an error.
      setUser(false);
    }
  };

  const canOnApp = (perm) => canOn(app?.attributes?.workspace_id, perm);
  // A stopped agent's status is changed on the agent's page; one that waits
  // for its approval is approved in the banner of its OAuth client.
  const agentStopped = isStoppedAgent(app?.attributes);
  const awaitingApproval = isWaitingProjectAgent(app?.attributes);
  // An agent outside a project that awaits its approval, also when its pending
  // client was removed: the token approvals still decide it.
  const agentAwaitsApproval =
    app?.attributes?.kind === "agent" &&
    !isMemberApp(app.attributes) &&
    app.attributes.awaiting_approval === true &&
    awaitsTokenApproval(app.attributes);
  // The agent of a project is reactivated in the project.
  const agentFollowsProject = followsProject(app?.attributes);

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(app);

  if (notFound) return <NotFound />;
  if (loading) return <CircularProgress />;
  if (!app) return <Typography>App not found</Typography>;

  const tokenChartOptions = {
    responsive: true,
    maintainAspectRatio: false,
    scales: {
      x: {
        type: "time",
        time: {
          unit: "day",
        },
        title: {
          display: true,
          text: "Date",
        },
        stacked: true,
      },
      y: {
        beginAtZero: true,
        title: {
          display: true,
          text: "Token Usage",
        },
        stacked: true,
      },
    },
    plugins: {
      legend: {
        position: "top",
      },
      title: {
        display: true,
        text: "Token Usage Over Time",
      },
      tooltip: {
        mode: 'index',
      },
    },
  };

  const costChartOptions = {
    responsive: true,
    maintainAspectRatio: false,
    scales: {
      x: {
        type: "time",
        time: {
          unit: "day",
        },
        title: {
          display: true,
          text: "Date",
        },
      },
      y: {
        beginAtZero: true,
        title: {
          display: true,
          text: "Cost ($)",
        },
      },
    },
    plugins: {
      legend: {
        position: "top",
      },
      title: {
        display: true,
        text: "Cost Over Time",
      },
    },
  };

  const interactionsChartOptions = {
    responsive: true,
    maintainAspectRatio: false,
    scales: {
      x: {
        type: "time",
        time: {
          unit: "day",
        },
        title: {
          display: true,
          text: "Date",
        },
      },
      y: {
        beginAtZero: true,
        title: {
          display: true,
          text: "Interactions Count",
        },
      },
    },
    plugins: {
      legend: {
        position: "top",
      },
      title: {
        display: true,
        text: "App Interactions Over Time",
      },
    },
  };

  const tokenChartData = {
    labels: tokenUsageAndCostData?.labels || [],
    datasets: [
      {
        label: "Prompt Tokens",
        data: tokenUsageAndCostData?.datasets[2]?.data || [],
        borderColor: "rgb(53, 162, 235)",
        backgroundColor: "rgba(53, 162, 235, 0.5)",
        fill: true,
      },
      {
        label: "Response Tokens",
        data: tokenUsageAndCostData?.datasets[3]?.data || [],
        borderColor: "rgb(75, 192, 192)",
        backgroundColor: "rgba(75, 192, 192, 0.5)",
        fill: true,
      },
      {
        label: "Cache Write Tokens",
        data: tokenUsageAndCostData?.datasets[4]?.data || [],
        borderColor: "rgb(255, 159, 64)",
        backgroundColor: "rgba(255, 159, 64, 0.5)",
        fill: true,
      },
      {
        label: "Cache Read Tokens",
        data: tokenUsageAndCostData?.datasets[5]?.data || [],
        borderColor: "rgb(153, 102, 255)",
        backgroundColor: "rgba(153, 102, 255, 0.5)",
        fill: true,
      },
    ],
  };

  const costChartData = {
    labels: tokenUsageAndCostData?.labels || [],
    datasets: [
      {
        label: "Cost",
        data: tokenUsageAndCostData?.datasets[1]?.data || [],
        borderColor: "rgb(255, 99, 132)",
        tension: 0.1,
      },
    ],
  };

  const interactionsChartData = {
    labels: appInteractionsData?.labels || [],
    datasets: [
      {
        label: "LLM Interactions",
        data: appInteractionsData?.data || [],
        borderColor: "rgb(54, 162, 235)",
        backgroundColor: "rgba(54, 162, 235, 0.2)",
        tension: 0.1,
        fill: true,
      },
    ],
  };

  const handleStartDateChange = (newDate) => {
    setStartDate(newDate);
  };

  const handleEndDateChange = (newDate) => {
    setEndDate(newDate);
  };

  return (
    <>
      {/* Edit sits in the header, as on the other detail pages: below the
          log browser it was a long scroll away (#236). */}
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          App details
          <ManagedBadge managedBy={managedBy} />
        </Typography>
        <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
          <SecondaryLinkButton
            startIcon={<ArrowBackIcon />}
            onClick={() => navigate("/admin/apps")}
            color="inherit"
          >
            Back to apps
          </SecondaryLinkButton>
          <Can permission={P.APPS_WRITE} workspaceId={app.attributes.workspace_id}>
            <ManagedLock locked={managedLocked} managedBy={managedBy}>
              <PrimaryButton
                variant="contained"
                startIcon={<EditIcon />}
                onClick={() => navigate(`/admin/apps/edit/${id}`)}
              >
                Edit app
              </PrimaryButton>
            </ManagedLock>
          </Can>
        </Box>
      </TitleBox>
      <ContentBox>
        <ManagedByProjectBanner attributes={app.attributes} />
        {app.attributes.kind === "agent" && (
          <Alert severity="info" sx={{ mb: 2 }} data-testid="agent-app-banner">
            This App is an agent.{" "}
            <RouterLink to={`/admin/agent-identities/${app.id}`}>Open the agent: status, bindings and spend</RouterLink>
          </Alert>
        )}
        {canReadAnalytics && (
          <>
        <Section title="Token Usage">
          <Box height={300} mb={4}>
            <Line options={tokenChartOptions} data={tokenChartData} />
          </Box>
        </Section>

        <Section title="Cost">
          <Box height={300} mb={4}>
            <Line options={costChartOptions} data={costChartData} />
          </Box>
        </Section>

        <Section title="App Interactions">
          <Box height={300} mb={4}>
            <Line options={interactionsChartOptions} data={interactionsChartData} />
          </Box>
          <Box mt={2} mb={4}>
            <DateRangePicker
              startDate={startDate}
              endDate={endDate}
              onStartDateChange={handleStartDateChange}
              onEndDateChange={handleEndDateChange}
            />
          </Box>
        </Section>
          </>
        )}

        {canReadAnalytics && (
        <AppMCPUsage
          client={apiClient}
          path={adminAppPath(id)}
          startDate={startDate}
          endDate={endDate}
          boundServers={app?.attributes?.mcp_servers || []}
          admin
        />
        )}

        <Section title="App Information">
          <ExternalIdField externalId={externalId} />
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Name:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{app.attributes.name}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Description:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{app.attributes.description}</FieldValue>
            </Grid>
            {app.attributes.project_id && !isMemberApp(app.attributes) && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>Charged to project:</FieldLabel>
                </Grid>
                <Grid item xs={9} data-testid="app-charged-to-project">
                  <FieldValue>{app.attributes.budget_code || `#${app.attributes.project_id}`}</FieldValue>
                </Grid>
              </>
            )}
            <Grid item xs={3}>
              <FieldLabel>User:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>
                {app.attributes.is_orphaned ? (
                  <Box display="flex" alignItems="center" gap={1}>
                    <Chip
                      icon={<WarningIcon />}
                      label="Orphaned App"
                      color="warning"
                      size="small"
                      variant="outlined"
                    />
                    <Typography variant="caption" color="text.secondary">
                      (Original user has been deleted)
                    </Typography>
                  </Box>
                ) : user ? (
                  user.attributes.name
                ) : user === false ? (
                  <Typography component="span" color="text.secondary" data-testid="app-owner-hidden">
                    User #{app.attributes.user_id}
                  </Typography>
                ) : (
                  "Loading..."
                )}
              </FieldValue>
            </Grid>
            {app.attributes.metadata?.governance_flags &&
              Object.keys(app.attributes.metadata.governance_flags).length > 0 && (
                <>
                  <Grid item xs={3}>
                    <FieldLabel>Governance flags:</FieldLabel>
                  </Grid>
                  <Grid item xs={9}>
                    <AppGovernanceFlags metadata={app.attributes.metadata} />
                  </Grid>
                </>
              )}
            <Grid item xs={3}>
              <FieldLabel>Model providers:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box display="flex" flexWrap="wrap" gap={1}>
                {llms.map((llm) => (
                  <Chip key={llm.id} label={llm.attributes.name} />
                ))}
              </Box>
            </Grid>
            {/* Model routers (Enterprise) come expanded on the app response. */}
            {(app.attributes.model_routers || []).length > 0 && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>Model routers:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <Box display="flex" flexWrap="wrap" gap={1} data-testid="app-model-routers">
                    {app.attributes.model_routers.map((router) => (
                      <Chip
                        key={router.id}
                        label={router.name}
                        component={RouterLink}
                        to={`/admin/model-routers/${router.id}`}
                        clickable
                      />
                    ))}
                  </Box>
                </Grid>
              </>
            )}
            {/* Semantic routers (Enterprise) likewise, with the model
                strings the app calls them with. */}
            {(app.attributes.semantic_routers || []).length > 0 && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>Semantic routers:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <Box display="flex" flexWrap="wrap" gap={1} data-testid="app-semantic-routers">
                    {app.attributes.semantic_routers.map((router) => (
                      <Chip
                        key={router.id}
                        label={router.models?.length ? `${router.name} (${router.models[0]})` : router.name}
                        component={RouterLink}
                        to={`/admin/semantic-routers/${router.id}`}
                        clickable
                      />
                    ))}
                  </Box>
                </Grid>
              </>
            )}
            <Grid item xs={3}>
              <FieldLabel>Data sources:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box display="flex" flexWrap="wrap" gap={1}>
                {datasources.map((datasource) => (
                  <Chip key={datasource.id} label={datasource.attributes.name} />
                ))}
              </Box>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Tools:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <Box display="flex" flexWrap="wrap" gap={1}>
                {tools.length > 0 ? (
                  tools.map((tool) => (
                    <Chip key={tool.id || `tool-${Math.random()}`} label={tool.attributes?.name || 'Unnamed tool'} />
                  ))
                ) : (
                  <Typography variant="body2">No tools associated.</Typography>
                )}
              </Box>
            </Grid>
            {/* Plugin Resources */}
            {pluginResources.length > 0 && pluginResources.map((pr) => (
              <React.Fragment key={`pr-${pr.plugin_id}-${pr.resource_type_slug}`}>
                <Grid item xs={3}>
                  <FieldLabel>{pr.resource_type_name || pr.resource_type_slug}:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <Box display="flex" flexWrap="wrap" gap={1}>
                    {(pr.instance_ids || []).map((instanceId) => (
                      <Chip key={instanceId} label={instanceId} />
                    ))}
                  </Box>
                </Grid>
              </React.Fragment>
            ))}
            <Grid item xs={3}>
              <FieldLabel>Managed Agents:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              {agentsLoading ? (
                <CircularProgress size={20} />
              ) : agents.length > 0 ? (
                <Box display="flex" flexWrap="wrap" gap={1}>
                  {agents.map((agent) => (
                    <Chip
                      key={agent.id}
                      label={agent.name}
                      component={RouterLink}
                      to={`/admin/agents/${agent.id}`}
                      clickable
                      color={agent.isActive ? 'primary' : 'default'}
                    />
                  ))}
                </Box>
              ) : (
                <Typography variant="body2">No managed agents using this app.</Typography>
              )}
            </Grid>
            {/* The Community Edition has no budgets and tracks no spend against them. */}
            {isEnterprise && (
              <>
                <Grid item xs={3}>
                  <FieldLabel>{budgetLabel(app.attributes.budget_period)}:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
                    <FieldValue>
                      {formatBudgetDisplay({
                        monthlyBudget: app.attributes.monthly_budget,
                        budgetPeriod: app.attributes.budget_period,
                        currentUsage: budgetUsageData?.current_usage,
                        percentage: budgetUsageData?.percentage,
                        budgetStartDate: app.attributes.budget_start_date || budgetUsageData?.start_date,
                        periodStart: budgetUsageData?.start_date,
                        periodEnd: budgetUsageData?.period_end,
                        currency: budgetUsageData?.currency
                      })}
                      {budgetUsageData?.mixed_currency_spend && Object.keys(budgetUsageData.mixed_currency_spend).length > 0 && (
                        <Typography variant="caption" display="block" color="error">
                          Mixed currencies this period: {Object.entries(budgetUsageData.mixed_currency_spend)
                            .sort(([a], [b]) => a.localeCompare(b))
                            .map(([currency, amount]) => `${currency} ${Number(amount).toFixed(2)}`)
                            .join(", ")}. Costs are not converted, so the budget refuses requests until the period ends.
                        </Typography>
                      )}
                    </FieldValue>
                    {app.attributes.monthly_budget && canOnApp(P.APPS_WRITE) && (
                      <Button
                        variant="outlined"
                        size="small"
                        onClick={() => setResetBudgetDialogOpen(true)}
                      >
                        Reset Budget
                      </Button>
                    )}
                  </Box>
                </Grid>
                <AppTeamBudgetRow app={app} FieldLabel={FieldLabel} FieldValue={FieldValue} />
              </>
            )}
          </Grid>
        </Section>

        {isEnterprise && (
          <AppTokenClientPanel
            appId={id}
            canWrite={canOnApp(P.APPS_WRITE)}
            canApprove={canOnApp(P.APPS_PUBLISH)}
            canReject={canOnApp(P.APPS_DELETE)}
            awaitingPortalApproval={app.attributes.awaiting_portal_approval === true || agentAwaitsApproval}
            onApprovalShown={setApprovalShown}
            projectAgent={isMemberApp(app.attributes)}
            agent={app.attributes.kind === "agent"}
            onApproved={() => {
              setSnackbar({
                open: true,
                message: `${app.attributes.kind === "agent" ? "Agent" : "App"} approved successfully`,
                severity: "success",
              });
              fetchAppDetails();
            }}
            onRejected={(kept) => {
              if (!kept) {
                navigate("/admin/apps", { state: { snackbar: { message: `${app.attributes.kind === "agent" ? "Agent" : "App"} rejected and deleted`, severity: "success" } } });
                return;
              }
              setSnackbar({ open: true, message: "Agent rejected", severity: "success" });
              fetchAppDetails();
            }}
          />
        )}

        <UsedBySection resourcePath="apps" id={id} objectLabel="app" />

        <AppGuardrails appId={id} />

        {credential && (
          <>
            <Section title="Credential Information">
              <Grid container spacing={2}>
                <Grid item xs={3}>
                  <FieldLabel>Key ID:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                    <FieldValue>{credential.attributes.key_id}</FieldValue>
                    <IconButton
                      size="small"
                      onClick={() =>
                        handleCopyToClipboard(
                          credential.attributes.key_id,
                          "Key ID",
                        )
                      }
                      sx={{ ml: 1 }}
                    >
                      <ContentCopyIcon fontSize="small" />
                    </IconButton>
                  </Box>
                </Grid>
                <Grid item xs={3}>
                  <FieldLabel>Secret:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                    <FieldValue>********</FieldValue>
                    <IconButton
                      size="small"
                      onClick={() =>
                        handleCopyToClipboard(
                          credential.attributes.secret,
                          "Secret",
                        )
                      }
                      sx={{ ml: 1 }}
                    >
                      <ContentCopyIcon fontSize="small" />
                    </IconButton>
                  </Box>
                </Grid>
                <Grid item xs={3}>
                  <FieldLabel>Status:</FieldLabel>
                </Grid>
                <Grid item xs={9}>
                  {/* Same words as the apps list and the portal (utils/appStatus.js). */}
                  <FieldValue data-testid="app-status">
                    {getAppStatus({
                      isActive: app?.attributes?.is_active,
                      credentialActive: credential.attributes.active,
                      agentStatus: agentStatusOf(app?.attributes),
                    })}
                  </FieldValue>
                </Grid>
                {agentStopped && !awaitingApproval && (
                  <Grid item xs={12}>
                    <Alert severity="warning" data-testid="agent-stopped">
                      {stoppedAgentText(app.attributes)}{" "}
                      {agentFollowsProject ? (
                        <RouterLink to={`/admin/projects/${app.attributes.project_id}`}>Open the project</RouterLink>
                      ) : (
                        <RouterLink to={`/admin/agent-identities/${app.id}`}>Open the agent</RouterLink>
                      )}
                    </Alert>
                  </Grid>
                )}
                {/* Left out while the OAuth client section offers to approve the
                    App: switching its key on alone would leave it waiting. */}
                {!agentStopped &&
                  !credential.attributes.active &&
                  !(isEnterprise && awaitsTokenApproval(app.attributes) && approvalShown !== false) &&
                  mayApproveKey(app.attributes, canOnApp) && (
                  <Grid item xs={12}>
                    <Box mt={2}>
                      <PrimaryOutlineButton
                        variant="contained"
                        color="primary"
                        onClick={handleApproveApp}
                      >
                        Approve this App
                      </PrimaryOutlineButton>
                    </Box>
                  </Grid>
                )}
              </Grid>
            </Section>

          </>
        )}

        {canReadProxyLogs && (
        <Section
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
          {logWindow && !searchParams.get("log_search") && (
            <Alert severity="info" sx={{ mb: 2 }}>
              {formatLogWindow(logWindow)}
            </Alert>
          )}
          <Box sx={{ mb: 2, maxWidth: 400 }}>
            <SearchInput
              value={proxyLogSearchTerm}
              onChange={handleProxyLogSearch}
              placeholder="Search request, response or request ID..."
            />
          </Box>
          <ProxyLogAgentFilters filters={agentFilters} onChange={setAgentFilters} />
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
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: "26.5%" }}>
                    Request
                  </StyledTableHeaderCell>
                  <StyledTableHeaderCell sx={{ verticalAlign: "top", width: "26.5%" }}>
                    Response
                  </StyledTableHeaderCell>
                </TableRow>
              </TableHead>
              <TableBody>
                {proxyLogs?.length === 0 && debouncedProxyLogSearch ? (
                  <TableRow>
                    <StyledTableCell colSpan={6} align="center">
                      No proxy logs found matching "{debouncedProxyLogSearch}"
                    </StyledTableCell>
                  </TableRow>
                ) : proxyLogs?.length > 0 ? (
                  proxyLogs.map((log) => (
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
                ) : proxyLogs && (
                  <TableRow>
                    <StyledTableCell colSpan={6} align="center">
                      No proxy logs for the selected period and filters.
                    </StyledTableCell>
                  </TableRow>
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
        )}

      </ContentBox>
      <Snackbar
        open={snackbar.open}
        autoHideDuration={6000}
        onClose={handleCloseSnackbar}
        anchorOrigin={{ vertical: "bottom", horizontal: "center" }}
      >
        <Alert
          onClose={handleCloseSnackbar}
          severity={snackbar.severity}
          sx={{ width: "100%" }}
        >
          {snackbar.message}
        </Alert>
      </Snackbar>

      <ExportProxyLogsModal
        open={exportModalOpen}
        onClose={() => setExportModalOpen(false)}
        sourceType="app"
        sourceId={parseInt(id)}
        initialStartDate={startDate}
        initialEndDate={endDate}
        initialSearch={debouncedProxyLogSearch}
        agentFiltersActive={Object.keys(agentParams).length > 0}
      />

      <ConfirmationDialog
        open={resetBudgetDialogOpen}
        title="Reset Budget Period"
        message="This will start a new budget period from today. Historical usage data will be preserved but won't count toward the current budget."
        confirmText="Are you sure you want to reset the budget period for this app?"
        buttonLabel="Reset Budget"
        onConfirm={handleResetBudget}
        onCancel={() => setResetBudgetDialogOpen(false)}
        iconName="hexagon-exclamation"
        iconColor="text.warningDefault"
        titleColor="text.warningDefault"
        backgroundColor="background.surfaceWarningDefault"
        borderColor="border.warningDefault"
        primaryButtonComponent="primary"
      />

      <ConfirmationDialog
        open={resetBudgetSuccessDialogOpen}
        title="Budget Reset Successfully"
        message="The budget period has been reset. To apply this change to edge gateways, you need to push a configuration update from the Edge Gateways page."
        confirmText="Would you like to go to the Edge Gateways page now?"
        buttonLabel="Go to Edge Gateways"
        onConfirm={() => {
          setResetBudgetSuccessDialogOpen(false);
          navigate("/admin/edge-gateways");
        }}
        onCancel={() => setResetBudgetSuccessDialogOpen(false)}
        iconName="hexagon-check"
        iconColor="text.successDefault"
        titleColor="text.successDefault"
        backgroundColor="background.surfaceSuccessDefault"
        borderColor="border.successDefault"
        primaryButtonComponent="primary"
      />
    </>
  );
};

export default AppDetails;
