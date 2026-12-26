import React, { useState, useEffect, useCallback } from "react";
import { formatCurrencySpend } from "../utils/currency";
import AppMCPConnect from "./AppMCPConnect";
import AppToolAccess from "./AppToolAccess";
import AppGuardrailBlocks from "./AppGuardrailBlocks";
import AgentSetup from "./connect/AgentSetup";
import { getAppAgentSetup } from "../services/appAgentSetupService";
import { useEditionOptional } from "../../admin/context/EditionContext";
import { toolMcpEnabled } from "../utils/toolEndpoints";
import { useParams, useNavigate, Link as RouterLink } from "react-router-dom";
import {
  Typography,
  CircularProgress,
  Box,
  Grid,
  Button,
  Divider,
  Chip,
  Paper,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  IconButton,
  Card,
  CardContent,
  Tooltip,
  Accordion,
  AccordionSummary,
  AccordionDetails,
  Alert,
  AlertTitle,
} from "@mui/material";
import DeleteIcon from "@mui/icons-material/Delete";
import VisibilityIcon from "@mui/icons-material/Visibility";
import VisibilityOffIcon from "@mui/icons-material/VisibilityOff";
import ContentCopyIcon from "@mui/icons-material/ContentCopy";
import HelpOutlineIcon from "@mui/icons-material/HelpOutline";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import { getConfig } from "../../config";
import { DangerButton, SecondaryLinkButton } from "../../admin/styles/sharedStyles";
import pubClient from "../../admin/utils/pubClient";
import AppStatusChip, { APP_STATUS, getAppStatusFromApp } from "./AppStatusChip";
import { Line } from "react-chartjs-2";
import DateRangePicker from "../../admin/components/common/DateRangePicker";
import AppMCPUsage from "../../admin/components/mcp-analytics/AppMCPUsage";
import { portalAppPath } from "../../admin/components/mcp-analytics/mcpAnalytics";
import { effectivePeriod } from "../../admin/utils/budgetFormatter";

import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  BarElement,
  Title,
  Tooltip as ChartTooltip,
  Legend,
  TimeScale,
} from "chart.js";
import "chartjs-adapter-date-fns";

ChartJS.register(
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  BarElement,
  Title,
  ChartTooltip,
  Legend,
  TimeScale
);

const SectionTitle = ({ children }) => (
  <Typography variant="h6" gutterBottom sx={{ mt: 3, mb: 2 }}>
    {children}
  </Typography>
);

const FieldLabel = ({ children, sx }) => (
  <Typography variant="subtitle2" color="text.secondary" sx={sx}>
    {children}
  </Typography>
);

const FieldValue = ({ children }) => (
  <Typography variant="body1">{children}</Typography>
);

const AppDetailView = () => {
  const [app, setApp] = useState(null);
  const [accessibleLLMs, setAccessibleLLMs] = useState([]);
  const [accessibleDatasources, setAccessibleDatasources] = useState([]);
  const [accessibleTools, setAccessibleTools] = useState([]);
  const [pluginResources, setPluginResources] = useState([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState(null);
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false);
  const [showSecret, setShowSecret] = useState(false);
  const [baseUrl, setBaseUrl] = useState("");
  const [proxyUrl, setProxyUrl] = useState("");
  const [toolDisplayUrl, setToolDisplayUrl] = useState("");
  const [datasourceDisplayUrl, setDatasourceDisplayUrl] = useState("");
  // Base path of the gateway's unified ("Main Ingress") OpenAI-compatible
  // endpoint. The backend is the only source of truth for it: the path is
  // configurable and the ingress can be switched off, so anything absent, empty
  // or unset means "not served" and we advertise nothing rather than guessing a
  // default and sending developers to a 404.
  const [unifiedRouterPath, setUnifiedRouterPath] = useState("");
  const [tokenUsageAndCostData, setTokenUsageAndCostData] = useState(null);
  const [budgetUsageData, setBudgetUsageData] = useState(null);
  const [appInteractionsData, setAppInteractionsData] = useState(null);
  const [startDate, setStartDate] = useState(
    new Date(new Date().getTime() - 30 * 24 * 60 * 60 * 1000)
      .toISOString()
      .split("T")[0],
  );
  const [endDate, setEndDate] = useState(
    new Date().toISOString().split("T")[0],
  );

  const { id } = useParams();
  const navigate = useNavigate();
  const edition = useEditionOptional();
  const isCommunity = Boolean(edition && !edition.loading && !edition.isEnterprise);
  // The Enterprise Edition has this on the Project page instead.
  const offersAgentSetup = isCommunity;
  const loadAgentSetup = useCallback((providerId) => getAppAgentSetup(id, providerId), [id]);

  const fetchAnalyticsData = useCallback(async (start, end) => {
    try {
      const [usageResponse, budgetResponse, interactionsResponse] = await Promise.all([
        pubClient.get(`/common/apps/${id}/analytics/usage`, {
          params: { start_date: start, end_date: end },
        }),
        pubClient.get(`/analytics/budget-usage-for-app`, {
          params: { app_id: id },
        }),
        pubClient.get(`/common/apps/${id}/analytics/interactions`, {
          params: { start_date: start, end_date: end },
        }),
      ]);
      setTokenUsageAndCostData(usageResponse.data);
      setBudgetUsageData(budgetResponse.data);
      setAppInteractionsData(interactionsResponse.data);
    } catch (error) {
      console.error("Error fetching usage and budget data", error);
    }
  }, [id]);
  const currentHost = window.location.hostname;

  useEffect(() => {
    const fetchData = async () => {
      try {
        const [appResponse, llmsResponse, datasourcesResponse, toolsResponse] = await Promise.all([
          pubClient.get(`/common/apps/${id}`),
          pubClient.get('/common/accessible-llms'),
          pubClient.get('/common/accessible-datasources'),
          pubClient.get('/common/accessible-tools'),
        ]);

        // Set the base URL for API endpoints
        const config = getConfig();
        const apiHost = config.api_host || window.location.origin;
        // Use proxyURL for proxy endpoints if available, otherwise fall back to apiHost
        const proxyUrlValue = config.proxyURL || `${window.location.protocol}//${window.location.hostname}:9090`;
        // Use separate display URLs for tools and datasources if configured
        const toolDisplayUrlValue = config.toolDisplayURL || proxyUrlValue;
        const datasourceDisplayUrlValue = config.dataSourceDisplayURL || proxyUrlValue;
        setBaseUrl(apiHost);
        setProxyUrl(proxyUrlValue);
        setToolDisplayUrl(toolDisplayUrlValue);
        setDatasourceDisplayUrl(datasourceDisplayUrlValue);
        setUnifiedRouterPath(config.unifiedRouterPath || "");

        const app = appResponse.data;
        setApp(app);

        // Filter accessible LLMs that are associated with the app
        const accessibleLLMs = llmsResponse.data;
        const appLLMIds = app.attributes.llm_ids || [];
        const filteredLLMs = accessibleLLMs.filter((llm) => appLLMIds.includes(parseInt(llm.id)));
        setAccessibleLLMs(filteredLLMs);

        // Filter accessible datasources that are associated with the app
        const accessibleDatasources = datasourcesResponse.data;
        const appDatasourceIds = app.attributes.datasource_ids || [];
        const filteredDatasources = accessibleDatasources.filter((ds) => appDatasourceIds.includes(parseInt(ds.id)));
        setAccessibleDatasources(filteredDatasources);

        // Filter accessible tools that are associated with the app
        const accessibleTools = toolsResponse.data;
        const appToolIds = app.attributes.tool_ids || [];
        const filteredTools = accessibleTools.filter((tool) => appToolIds.includes(parseInt(tool.id)));
        setAccessibleTools(filteredTools);

        // Load plugin resource associations
        if (app.attributes.plugin_resources && app.attributes.plugin_resources.length > 0) {
          setPluginResources(app.attributes.plugin_resources);
        } else {
          // Try dedicated endpoint
          try {
            const prResp = await pubClient.get(`/common/apps/${id}/plugin-resources`);
            setPluginResources(prResp.data?.data || []);
          } catch {
            // Plugin resources not available
          }
        }

        // Fetch analytics data
        await fetchAnalyticsData(startDate, endDate);

        setLoading(false);
      } catch (error) {
        console.error("Error:", error);
        setError("Failed to load app details");
        setLoading(false);
      }
    };

    fetchData();
  }, [id, currentHost, startDate, endDate, fetchAnalyticsData]);

  const toggleSecretVisibility = () => {
    setShowSecret(!showSecret);
  };

  const generateVendorEndpointURL = (path, llm) => {
    const v1Suffix = "v1"

    const { name, vendor } = llm.attributes
    const baseUrl = generateEndpointUrl(path, name)

    switch (vendor) {
      case "google_ai":
        return joinUrlParts(baseUrl, v1Suffix)
      default:
        return baseUrl
    }
  }

  const generateEndpointUrl = (path, name) => {
    const slug = generateSlug(name);
    // Use proxyUrl for LLM proxy endpoints
    return `${proxyUrl}${path}${slug}`;
  };

  // Tool endpoints come from the API (portal/utils/toolEndpoints.js): the
  // slug is computed server-side and cannot be rebuilt from the name here.

  const generateDatasourceEndpointUrl = (path, name) => {
    const slug = generateSlug(name);
    // Use datasourceDisplayUrl for datasource endpoints
    return `${datasourceDisplayUrl}${path}${slug}`;
  };

  // Helper to join URL parts ensuring proper slash handling
  const joinUrlParts = (...parts) => {
    return parts
      .map((part, index) => {
        if (index === 0) {
          // Remove trailing slash from first part
          return part.replace(/\/+$/, '');
        }
        // Remove leading and trailing slashes from middle parts, only trailing from last
        if (index === parts.length - 1) {
          return part.replace(/^\/+/, '');
        }
        return part.replace(/^\/+/, '').replace(/\/+$/, '');
      })
      .join('/');
  };

  // Unified ("Main Ingress") endpoint helpers. The base path is whatever the
  // gateway reports (default "/v1"), so nothing here hardcodes it.
  const unifiedBaseUrl = () => joinUrlParts(proxyUrl, unifiedRouterPath);

  const unifiedChatCompletionsUrl = () =>
    joinUrlParts(proxyUrl, unifiedRouterPath, "chat/completions");

  // The model string the Main Ingress expects for a given LLM: "<llm-slug>/<model>".
  // Prefer the LLM's default model for the example, then its first allowed model,
  // and fall back to a placeholder when the admin has configured neither.
  const unifiedModelExample = (llm) => {
    const slug = generateSlug(llm.attributes.name);
    const model =
      llm.attributes.default_model ||
      (llm.attributes.allowed_models || [])[0] ||
      "<model>";
    return `${slug}/${model}`;
  };

  const copyToClipboard = (text) => {
    navigator.clipboard
      .writeText(text)
      .then(() => {
        console.log("Text copied to clipboard");
      })
      .catch((err) => {
        console.error("Failed to copy text: ", err);
      });
  };

  const handleDeleteClick = () => {
    setDeleteDialogOpen(true);
  };

  const handleDeleteConfirm = async () => {
    try {
      await pubClient.delete(`/common/apps/${id}`);
      setDeleteDialogOpen(false);
      navigate("/portal/apps", { replace: true });
    } catch (err) {
      console.error("Error deleting app:", err);
      setError("Failed to delete app. Please try again later.");
      setDeleteDialogOpen(false);
    }
  };

  const handleDeleteCancel = () => {
    setDeleteDialogOpen(false);
  };

  const generateSlug = (name) => {
    return name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/(^-|-$)/g, "");
  };

  if (loading) return <CircularProgress />;
  if (error) return <Typography color="error">{error}</Typography>;
  if (!app) return <Typography>App not found</Typography>;

  // The chip, the notice and the MCP section all go by this one.
  const status = getAppStatusFromApp(app);

  // Where the budget came from. The API does not record it today, and the
  // portal's app builder has no budget field, so any budget on a portal App
  // is the platform default. If the backend starts reporting budget_source,
  // only the default-derived values keep the "(platform default)" label.
  const budgetSource = app.attributes.budget_source;
  const budgetFromTeam = budgetSource === "team";
  const budgetIsPlatformDefault =
    !budgetSource || budgetSource === "platform_default" || budgetSource === "default";
  // null is "no limit"; 0 is a budget of zero (requests are refused).
  const budget = app.attributes.monthly_budget;
  const hasBudget = budget !== null && budget !== undefined;
  // The period the budget renews over; an App in a team has its team's.
  const budgetPeriod = effectivePeriod(app.attributes.budget_period);

  const appLLMs = accessibleLLMs.filter((llm) =>
    (app.attributes.llm_ids || []).includes(Number(llm.id))
  );
  const appDatasources = accessibleDatasources.filter((datasource) =>
    (app.attributes.datasource_ids || []).includes(Number(datasource.id)),
  );

  const appTools = accessibleTools.filter((tool) =>
    (app.attributes.tool_ids || []).includes(Number(tool.id)),
  );

  // Model routers granted to the app: [{id, name, slug}]. They are called on
  // the Main Ingress as "<router-slug>/<model>".
  const modelRouters = app.attributes.model_routers || [];
  // Semantic routers granted to the app: [{id, name, slug, models}]. Also
  // called on the Main Ingress, as "<router-slug>/auto" (or a route name).
  const semanticRouters = app.attributes.semantic_routers || [];

  return (
    <Box sx={{p: 4}}>
      <Box sx={{ mb: 3, display: "flex", justifyContent: "space-between" }}>
        <Box>
          <Typography variant="h4" component="h1">
            {app.attributes.name}
          </Typography>
          <Typography variant="body1" color="textSecondary">
            {app.attributes.description}
          </Typography>
        </Box>
        <Box>
          <SecondaryLinkButton onClick={() => navigate("/portal/apps")}>
            Back to Apps
          </SecondaryLinkButton>
        </Box>
      </Box>
      
      {/* Analytics Charts */}
      <SectionTitle>Token Usage</SectionTitle>
      <Box height={300} mb={4}>
        <Line options={{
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
        }} data={{
          labels: tokenUsageAndCostData?.labels || [],
          datasets: [
            {
              label: "Prompt Tokens",
              data: tokenUsageAndCostData?.datasets?.[2]?.data || [],
              borderColor: "rgb(53, 162, 235)",
              backgroundColor: "rgba(53, 162, 235, 0.5)",
              fill: true,
            },
            {
              label: "Response Tokens",
              data: tokenUsageAndCostData?.datasets?.[3]?.data || [],
              borderColor: "rgb(75, 192, 192)",
              backgroundColor: "rgba(75, 192, 192, 0.5)",
              fill: true,
            },
            {
              label: "Cache Write Tokens",
              data: tokenUsageAndCostData?.datasets?.[4]?.data || [],
              borderColor: "rgb(255, 159, 64)",
              backgroundColor: "rgba(255, 159, 64, 0.5)",
              fill: true,
            },
            {
              label: "Cache Read Tokens",
              data: tokenUsageAndCostData?.datasets?.[5]?.data || [],
              borderColor: "rgb(153, 102, 255)",
              backgroundColor: "rgba(153, 102, 255, 0.5)",
              fill: true,
            },
          ],
        }} />
      </Box>

      <SectionTitle>Cost</SectionTitle>
      <Box height={300} mb={4}>
        <Line options={{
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
        }} data={{
          labels: tokenUsageAndCostData?.labels || [],
          datasets: [
            {
              label: "Cost",
              data: tokenUsageAndCostData?.datasets?.[1]?.data || [],
              borderColor: "rgb(255, 99, 132)",
              tension: 0.1,
            },
          ],
        }} />
      </Box>

      <SectionTitle>App Interactions</SectionTitle>
      <Box height={300} mb={4}>
        <Line options={{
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
                text: "Number of Interactions",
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
        }} data={{
          labels: appInteractionsData?.labels || [],
          datasets: [
            {
              label: "Interactions",
              data: appInteractionsData?.data || [],
              borderColor: "rgb(255, 206, 86)",
              backgroundColor: "rgba(255, 206, 86, 0.2)",
              tension: 0.1,
            },
          ],
        }} />
      </Box>
      <Box mt={2} mb={4}>
        <DateRangePicker
          startDate={startDate}
          endDate={endDate}
          onStartDateChange={(newDate) => {
            setStartDate(newDate);
            fetchAnalyticsData(newDate, endDate);
          }}
          onEndDateChange={(newDate) => {
            setEndDate(newDate);
            fetchAnalyticsData(startDate, newDate);
          }}
        />
      </Box>

      {app && (
        <AppMCPUsage
          client={pubClient}
          path={portalAppPath(id)}
          startDate={startDate}
          endDate={endDate}
          boundServers={app.attributes?.mcp_servers || []}
        />
      )}

      <AppGuardrailBlocks client={pubClient} appId={id} />

      {/* Main App Details Paper */}
      <Paper sx={{ p: 3, mb: 3 }}>
        <Box
          display="flex"
          justifyContent="space-between"
          alignItems="center"
          mb={3}
        >
          <Typography variant="h5" sx={{ color: "black" }}>
            App Details
          </Typography>
        </Box>

        <SectionTitle>App Information</SectionTitle>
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
          <Grid item xs={3}>
            <FieldLabel>Status:</FieldLabel>
          </Grid>
          <Grid item xs={9}>
            {/* The one status for the App. It used to say "Inactive" here and
                "Pending approval" beside the credential for the same App. */}
            <AppStatusChip status={status} />
          </Grid>
          <Grid item xs={3}>
            <FieldLabel>Data sources:</FieldLabel>
          </Grid>
          <Grid item xs={9}>
            <Box display="flex" flexWrap="wrap" gap={1}>
              {appDatasources.length > 0 ? appDatasources.map((ds) => (
                <Chip key={ds.id} label={ds.attributes.name} />
              )) : <Typography variant="body2">No data sources associated.</Typography>}
            </Box>
          </Grid>
          <Grid item xs={3}>
            <FieldLabel>Model providers:</FieldLabel>
          </Grid>
          <Grid item xs={9}>
            <Box display="flex" flexWrap="wrap" gap={1}>
              {appLLMs.length > 0 ? appLLMs.map((llm) => (
                <Chip key={llm.id} label={llm.attributes.name} />
              )) : <Typography variant="body2">No model providers associated.</Typography>}
            </Box>
          </Grid>
          <Grid item xs={3}>
            <FieldLabel>Tools:</FieldLabel>
          </Grid>
          <Grid item xs={9}>
            <Box display="flex" flexWrap="wrap" gap={1}>
              {appTools.length > 0 ? appTools.map((tool) => (
                <Chip key={tool.id} label={tool.attributes.name} />
              )) : <Typography variant="body2">No tools associated.</Typography>}
            </Box>
          </Grid>
          {(app.attributes.mcp_servers || []).length > 0 && (
            <>
              <Grid item xs={3}>
                <FieldLabel>MCP servers:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box display="flex" flexWrap="wrap" gap={1} data-testid="app-mcp-servers">
                  {app.attributes.mcp_servers.map((server) => (
                    <Chip key={server.id} label={server.name} />
                  ))}
                </Box>
              </Grid>
            </>
          )}
          {modelRouters.length > 0 && (
            <>
              <Grid item xs={3}>
                <FieldLabel>Model routers:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box display="flex" flexWrap="wrap" gap={1} data-testid="app-model-routers">
                  {modelRouters.map((router) => (
                    <Chip key={router.id} label={router.name} />
                  ))}
                </Box>
              </Grid>
            </>
          )}
          {semanticRouters.length > 0 && (
            <>
              <Grid item xs={3}>
                <FieldLabel>Semantic routers:</FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box display="flex" flexWrap="wrap" gap={1} data-testid="app-semantic-routers">
                  {semanticRouters.map((router) => (
                    <Chip key={router.id} label={router.name} />
                  ))}
                </Box>
              </Grid>
            </>
          )}
          {/* Plugin Resources */}
          {pluginResources.length > 0 && pluginResources.map((pr) => (
            <React.Fragment key={`pr-${pr.plugin_id || ''}-${pr.resource_type_slug || ''}`}>
              <Grid item xs={3}>
                <FieldLabel>{pr.resource_type_name || pr.resource_type_slug || 'Plugin Resources'}:</FieldLabel>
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
          {/* The Community Edition has no budgets and tracks no spend against them. */}
          {!isCommunity && (
            <>
              <Grid item xs={3}>
                {/* The portal's app builder has no budget field, so a budget on a
                    portal App was never chosen by the developer: it is the
                    platform's DEFAULT_APP_BUDGET applied on creation (or a value an
                    administrator set later). Say where it came from rather than
                    presenting "$100" as something the developer decided. */}
                <FieldLabel>
                  {hasBudget && budgetFromTeam
                    ? `Budget (${budgetPeriod}, from your team):`
                    : hasBudget && Number(budget) > 0 && budgetIsPlatformDefault
                      ? `Budget (${budgetPeriod}, platform default):`
                      : `Budget (${budgetPeriod}):`}
                </FieldLabel>
              </Grid>
              <Grid item xs={9}>
                <Box>
                  <FieldValue>
                    {!hasBudget
                      ? 'No budget limit'
                      : Number(budget) === 0
                        ? '$0: requests are refused'
                        : `$${budget}`}
                  </FieldValue>
                  {hasBudget && budgetFromTeam && (
                    <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
                      Allocated from your team&apos;s budget. Ask an administrator if you need more.
                    </Typography>
                  )}
                  {hasBudget && Number(budget) > 0 && budgetIsPlatformDefault && (
                    <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
                      Applied automatically from the platform&apos;s default app budget.
                      An administrator can change it.
                    </Typography>
                  )}
                  {budgetUsageData?.mixed_currency_spend && Object.keys(budgetUsageData.mixed_currency_spend).length > 0 ? (
                    <Typography variant="body2" color="error" sx={{ mt: 1 }}>
                      Mixed currencies this period ({formatCurrencySpend(budgetUsageData.mixed_currency_spend)}). Costs are not converted, so the budget refuses requests until the period ends.
                    </Typography>
                  ) : budgetUsageData?.current_usage != null && budgetUsageData?.start_date && (
                    <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
                      Current usage: {budgetUsageData.currency && budgetUsageData.currency !== "USD" ? `${budgetUsageData.currency} ` : "$"}{budgetUsageData.current_usage.toFixed(2)} ({budgetUsageData.percentage?.toFixed(1) || 0}%) since {new Date(budgetUsageData.start_date).toLocaleDateString() || 'N/A'}
                    </Typography>
                  )}
                </Box>
              </Grid>
            </>
          )}
        </Grid>

        <Divider sx={{ my: 3 }} />

        <SectionTitle>Credential Information</SectionTitle>
        {/* A portal-created App's credential is minted inactive and an
            administrator has to approve the App before the key works. The
            portal said "submitted for approval" once, on the previous screen,
            and then showed a secret you could copy with nothing indicating it
            was not yet live -- so the state was discovered as a 401. */}
        {[APP_STATUS.AGENT_SUSPENDED, APP_STATUS.AGENT_REVOKED].includes(status) && (
          <Alert severity="warning" sx={{ mb: 2 }} data-testid="agent-stopped">
            {status === APP_STATUS.AGENT_REVOKED
              ? "This agent is revoked, which is final. The key below stays off."
              : "This agent is suspended. The key below stays off at least until the agent is resumed."}{" "}
            <RouterLink to={`/portal/agents/${app.id}`}>Open the agent</RouterLink>
          </Alert>
        )}
        {/* An agent can also be inactive because it waits for its approval;
            the App does not say which, the agent's page does. */}
        {status === APP_STATUS.DISABLED && app.attributes.agent_status && (
          <Alert severity="info" sx={{ mb: 2 }} data-testid="agent-off">
            This agent is switched off, or it waits for an administrator&apos;s approval.
            The key below does not work.{" "}
            <RouterLink to={`/portal/agents/${app.id}`}>Open the agent</RouterLink>
          </Alert>
        )}
        {status === APP_STATUS.AWAITING_APPROVAL && (
          <Alert severity="info" sx={{ mb: 2 }}>
            <AlertTitle>Awaiting approval</AlertTitle>
            This credential is not active yet. An administrator has to approve
            this app before the key below will work — requests made with it
            will be rejected with <strong>401 Unauthorized</strong> until then.
          </Alert>
        )}
        <Grid
          container
          spacing={2}
          sx={{
            // Greyed while pending, so the credential does not read as usable.
            opacity: app.attributes.credential.active ? 1 : 0.6,
          }}
        >
          <Grid item xs={3}>
            <FieldLabel>Key ID:</FieldLabel>
          </Grid>
          <Grid item xs={9}>
            {/* The API serialises this as key_id (CredentialDetail); keyID
                read as undefined and the field rendered blank. */}
            <FieldValue>{app.attributes.credential.key_id}</FieldValue>
          </Grid>
          <Grid item xs={3}>
            <FieldLabel>Secret:</FieldLabel>
          </Grid>
          <Grid item xs={9}>
            {/* An agent's key is shown once, when it is registered, and the
                API never returns it again (znqr.70). */}
            {!app.attributes.credential.secret ? (
              <FieldValue>Shown once, when the agent was registered</FieldValue>
            ) : (
              <Box display="flex" alignItems="center">
                <FieldValue>
                  {showSecret
                    ? app.attributes.credential.secret
                    : "••••••••••••••••"}
                </FieldValue>
                <IconButton onClick={toggleSecretVisibility} size="small">
                  {showSecret ? <VisibilityOffIcon /> : <VisibilityIcon />}
                </IconButton>
                <IconButton
                  onClick={() =>
                    copyToClipboard(app.attributes.credential.secret)
                  }
                  size="small"
                >
                  <ContentCopyIcon />
                </IconButton>
              </Box>
            )}
          </Grid>
        </Grid>

        <Box mt={4}>
          <DangerButton
            variant="contained"
            color="error"
            startIcon={<DeleteIcon />}
            onClick={handleDeleteClick}
          >
            Delete App
          </DangerButton>
        </Box>
      </Paper>

      {offersAgentSetup && app.attributes.is_active !== false && app.attributes.credential.active && (
        <Paper sx={{ p: 3, mb: 3 }} data-testid="agent-setup">
          <SectionTitle>Set up a coding agent</SectionTitle>
          <AgentSetup load={loadAgentSetup} keyName="this App's secret" />
        </Paper>
      )}

      <Paper sx={{ p: 3 }}>
        <SectionTitle>Model Provider Access Details</SectionTitle>

        {/* Three shapes of endpoint are on offer and they are easy to confuse, so
            say up-front what each one is for before listing any URLs. */}
        <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
          Every endpoint below is authenticated with this app&apos;s credential and
          enforces the same policies, budgets and filters. They differ in how you
          choose the model:{" "}
          <strong>Main Ingress</strong> is one URL covering every model provider in this app and
          picks the model provider from the request body, while the{" "}
          <strong>per-provider endpoints</strong> pin one model provider into the URL itself.
        </Typography>

        {/* Main Ingress: the gateway's unified OpenAI-compatible ingress. It is
            app-scoped rather than per-LLM, so it lives above the LLM cards. */}
        {unifiedRouterPath && appLLMs.length > 0 && (
          <Card
            sx={{ mb: 3, border: "1px solid", borderColor: "primary.main" }}
          >
            <CardContent>
              <Box sx={{ display: "flex", alignItems: "center", gap: 1, mb: 1 }}>
                <Typography variant="h6">Main Ingress</Typography>
                <Chip
                  size="small"
                  color="primary"
                  variant="outlined"
                  label="One endpoint, all model providers"
                />
              </Box>
              <Typography variant="body2" color="text.secondary" mb={2}>
                A single OpenAI-compatible endpoint that fronts every model provider this app
                can access. The model provider is selected per request from the{" "}
                <code>model</code> field, so a client can switch model or vendor
                without changing its base URL or credential.
              </Typography>

              <Typography variant="subtitle2" sx={{ fontWeight: "bold", mb: 0.5 }}>
                Use this when
              </Typography>
              <Box component="ul" sx={{ mt: 0, mb: 2, pl: 3 }}>
                <Typography component="li" variant="body2" color="text.secondary">
                  Your client already speaks the OpenAI Chat Completions API (OpenAI
                  SDKs, LangChain, and most off-the-shelf AI tooling).
                </Typography>
                <Typography component="li" variant="body2" color="text.secondary">
                  You want one base URL for the whole app and want to choose the
                  model at request time, including across vendors.
                </Typography>
                <Typography component="li" variant="body2" color="text.secondary">
                  You are configuring a tool that only lets you set one base URL and
                  one API key.
                </Typography>
              </Box>

              <Box sx={{ display: "flex", alignItems: "center", mb: 1 }}>
                <FieldLabel sx={{ minWidth: "130px" }}>MAIN INGRESS:</FieldLabel>
                <Box>
                  <Tooltip title="OpenAI-compatible ingress for every model provider in this app. The vendor prefix in the model field selects which model provider handles the request.">
                    <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                  </Tooltip>
                </Box>
                <Box sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}>
                  <Typography
                    variant="body2"
                    component="code"
                    sx={{
                      fontFamily: "monospace",
                      bgcolor: "background.paper",
                      p: 1,
                      borderRadius: 1,
                      flexGrow: 1,
                    }}
                  >
                    {unifiedChatCompletionsUrl()}
                  </Typography>
                  <IconButton
                    onClick={() => copyToClipboard(unifiedChatCompletionsUrl())}
                    size="small"
                  >
                    <ContentCopyIcon />
                  </IconButton>
                </Box>
              </Box>

              <Box sx={{ display: "flex", alignItems: "center", mb: 2 }}>
                <FieldLabel sx={{ minWidth: "130px" }}>SDK BASE URL:</FieldLabel>
                <Box>
                  <Tooltip title="Set this as base_url / OPENAI_BASE_URL in an OpenAI SDK and use the app secret as the API key. The SDK appends /chat/completions and /models itself.">
                    <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                  </Tooltip>
                </Box>
                <Box sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}>
                  <Typography
                    variant="body2"
                    component="code"
                    sx={{
                      fontFamily: "monospace",
                      bgcolor: "background.paper",
                      p: 1,
                      borderRadius: 1,
                      flexGrow: 1,
                    }}
                  >
                    {unifiedBaseUrl()}
                  </Typography>
                  <IconButton
                    onClick={() => copyToClipboard(unifiedBaseUrl())}
                    size="small"
                  >
                    <ContentCopyIcon />
                  </IconButton>
                </Box>
              </Box>

              {/* The two caveats that make this endpoint different from the per-LLM
                  ones. Both are 400-level failures if you get them wrong, so they
                  are called out rather than buried in a tooltip. */}
              <Alert severity="info" sx={{ mb: 2 }}>
                <AlertTitle>Different model configuration</AlertTitle>
                <Box component="ul" sx={{ m: 0, pl: 2.5 }}>
                  <Typography component="li" variant="body2">
                    <strong>Models must be namespaced.</strong> Send{" "}
                    <code>&lt;llm-slug&gt;/&lt;model&gt;</code> rather than a bare model
                    name — the prefix picks the model provider. A bare name is rejected with{" "}
                    <strong>400</strong>. See the prefixes for this app below.
                  </Typography>
                  <Typography component="li" variant="body2">
                    <strong>OpenAI format only.</strong> Requests and responses use the
                    OpenAI Chat Completions schema whatever the upstream vendor is. To
                    use a vendor&apos;s own SDK and native parameters, use that
                    model provider&apos;s vendor-native endpoint below instead.
                  </Typography>
                  <Typography component="li" variant="body2">
                    Streaming and non-streaming are both handled automatically from{" "}
                    <code>stream: true</code>, and{" "}
                    <code>GET {joinUrlParts(unifiedBaseUrl(), "models")}</code> lists
                    every model this app can call, already namespaced.
                  </Typography>
                </Box>
              </Alert>

              <Typography variant="subtitle2" sx={{ fontWeight: "bold", mb: 1 }}>
                Model names for this app
              </Typography>
              <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                {appLLMs.map((llm) => (
                  <Box
                    key={`unified-${llm.id}`}
                    sx={{ display: "flex", alignItems: "center" }}
                  >
                    <FieldLabel sx={{ minWidth: "200px" }}>
                      {llm.attributes.name}:
                    </FieldLabel>
                    <Box
                      sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}
                    >
                      <Typography
                        variant="body2"
                        component="code"
                        sx={{
                          fontFamily: "monospace",
                          bgcolor: "background.paper",
                          p: 1,
                          borderRadius: 1,
                          flexGrow: 1,
                        }}
                      >
                        {unifiedModelExample(llm)}
                      </Typography>
                      <IconButton
                        onClick={() => copyToClipboard(unifiedModelExample(llm))}
                        size="small"
                      >
                        <ContentCopyIcon />
                      </IconButton>
                    </Box>
                  </Box>
                ))}
              </Box>
              <Typography
                variant="caption"
                color="text.secondary"
                sx={{ display: "block", mt: 1 }}
              >
                Any model the administrator has allowed on a model provider works with that
                model provider&apos;s prefix — the names above are examples using each
                model provider&apos;s default model.
              </Typography>
            </CardContent>
          </Card>
        )}

        {/* Model routers are reached only through the Main Ingress: the
            router slug takes the place of the LLM slug in the model field. */}
        {modelRouters.length > 0 && (
          <Card sx={{ mb: 3 }} data-testid="app-model-routers-ingress">
            <CardContent>
              <Typography variant="h6" sx={{ mb: 1 }}>
                Model Routers
              </Typography>
              <Typography variant="body2" color="text.secondary" mb={2}>
                A model router picks a model provider for each request from the model
                name. Call it on the Main Ingress
                {unifiedRouterPath ? (
                  <>
                    {" "}(<code>{unifiedChatCompletionsUrl()}</code>)
                  </>
                ) : null}{" "}
                with the model written as{" "}
                <code>&lt;router-slug&gt;/&lt;model&gt;</code>. This app reaches
                the router&apos;s model providers only through the router.
              </Typography>
              {!unifiedRouterPath && (
                <Alert severity="warning" sx={{ mb: 2 }}>
                  The gateway does not serve the Main Ingress, so model routers
                  cannot be called. Ask an administrator to enable it.
                </Alert>
              )}
              <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                {modelRouters.map((router) => (
                  <Box
                    key={`router-${router.id}`}
                    sx={{ display: "flex", alignItems: "center", flexWrap: "wrap", gap: 1 }}
                  >
                    <FieldLabel sx={{ minWidth: "200px" }}>{router.name}:</FieldLabel>
                    <Typography
                      variant="body2"
                      component="code"
                      sx={{
                        fontFamily: "monospace",
                        bgcolor: "background.paper",
                        p: 1,
                        borderRadius: 1,
                      }}
                    >
                      {`${router.slug}/<model>`}
                    </Typography>
                    <Button
                      size="small"
                      component={RouterLink}
                      to={`/portal/catalog/model-routers/${router.id}`}
                    >
                      See its models
                    </Button>
                  </Box>
                ))}
              </Box>
            </CardContent>
          </Card>
        )}

        {/* Semantic routers, like model routers, are reached only through
            the Main Ingress. */}
        {semanticRouters.length > 0 && (
          <Card sx={{ mb: 3 }} data-testid="app-semantic-routers-ingress">
            <CardContent>
              <Typography variant="h6" sx={{ mb: 1 }}>
                Semantic Routers
              </Typography>
              <Typography variant="body2" color="text.secondary" mb={2}>
                A semantic router picks a route for each request from what the
                prompt is about. Call it on the Main Ingress
                {unifiedRouterPath ? (
                  <>
                    {" "}(<code>{unifiedChatCompletionsUrl()}</code>)
                  </>
                ) : null}{" "}
                with the model written as{" "}
                <code>&lt;router-slug&gt;/auto</code>. This app reaches the
                router&apos;s model providers only through the router.
              </Typography>
              {!unifiedRouterPath && (
                <Alert severity="warning" sx={{ mb: 2 }}>
                  The gateway does not serve the Main Ingress, so semantic
                  routers cannot be called. Ask an administrator to enable it.
                </Alert>
              )}
              <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                {semanticRouters.map((router) => (
                  <Box
                    key={`semantic-router-${router.id}`}
                    sx={{ display: "flex", alignItems: "center", flexWrap: "wrap", gap: 1 }}
                  >
                    <FieldLabel sx={{ minWidth: "200px" }}>{router.name}:</FieldLabel>
                    {(router.models?.length ? router.models : [`${router.slug}/auto`]).map((model) => (
                      <Typography
                        key={model}
                        variant="body2"
                        component="code"
                        sx={{
                          fontFamily: "monospace",
                          bgcolor: "background.paper",
                          p: 1,
                          borderRadius: 1,
                        }}
                      >
                        {model}
                      </Typography>
                    ))}
                    <Button
                      size="small"
                      component={RouterLink}
                      to={`/portal/catalog/semantic-routers/${router.id}`}
                    >
                      See its routes
                    </Button>
                  </Box>
                ))}
              </Box>
            </CardContent>
          </Card>
        )}

        {appLLMs.length > 0 && (
          <Typography variant="subtitle1" sx={{ fontWeight: "bold", mb: 2 }}>
            Per-Provider Endpoints
          </Typography>
        )}
        {appLLMs.map((llm) => (
          <Card key={llm.id} sx={{ mb: 3 }}>
            <CardContent>
              <Typography variant="h6">{llm.attributes.name}</Typography>
              <Typography variant="body2" color="text.secondary" mb={2}>
                {llm.attributes.short_description}
              </Typography>

              {/* Vendor-native pass-through. Named for what it does rather than
                  "Unified", which now means the app-wide Main Ingress above. */}
              <Typography
                variant="subtitle1"
                sx={{
                  fontWeight: "bold",
                  mt: 2,
                  mb: 1,
                }}
              >
                Vendor-native Endpoint
              </Typography>
              <Typography variant="body2" sx={{ mb: 2 }}>
                Passes your request through in this vendor&apos;s own API format,
                preserving vendor-specific parameters and response fields. Streaming
                and non-streaming are detected automatically from the request.{" "}
                <strong>Use this when</strong> you are working with the vendor&apos;s
                own SDK, or need a capability the OpenAI schema cannot express.
              </Typography>

              <Box sx={{ display: "flex", alignItems: "center", mb: 2 }}>
                <FieldLabel sx={{ minWidth: "100px" }}>VENDOR API:</FieldLabel>
                <Box>
                  <Tooltip title="Pass-through to the vendor's native API for this model provider. Automatically detects streaming vs non-streaming requests. Use with your vendor's native SDK.">
                    <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                  </Tooltip>
                </Box>
                <Box
                  sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}
                >
                  <Typography
                    variant="body2"
                    component="code"
                    sx={{
                      fontFamily: "monospace",
                      bgcolor: "background.paper",
                      p: 1,
                      borderRadius: 1,
                      flexGrow: 1,
                    }}
                  >
                    {generateVendorEndpointURL("/llm/call/", llm)}
                  </Typography>
                  <IconButton
                    onClick={() =>
                      copyToClipboard(
                        generateVendorEndpointURL("/llm/call/", llm),
                      )
                    }
                    size="small"
                  >
                    <ContentCopyIcon />
                  </IconButton>
                </Box>
              </Box>

              {/* OpenAI Compatible Endpoint Section */}
              <Typography
                variant="subtitle1"
                sx={{
                  fontWeight: "bold",
                  mt: 2,
                  mb: 1,
                }}
              >
                OpenAI-Compatible Endpoint
              </Typography>
              <Typography variant="body2" sx={{ mb: 2 }}>
                Speaks the OpenAI Chat Completions API but is pinned to this one model provider:
                the URL names the model provider, so the <code>model</code> field takes a plain
                vendor model name (or is omitted, falling back to the default model
                the administrator configured).{" "}
                <strong>Use this when</strong> a client should only ever reach this
                model provider, or when a tool cannot send a namespaced{" "}
                <code>&lt;llm-slug&gt;/&lt;model&gt;</code> model string as the Main
                Ingress requires.
              </Typography>

              <Box sx={{ display: "flex", alignItems: "center" }}>
                <FieldLabel sx={{ minWidth: "100px" }}>OpenAI API:</FieldLabel>
                <Box>
                  <Tooltip title="This endpoint exposes an OpenAI-compatible API but translates your requests to the upstream vendor (using the default model defined by the admin)">
                    <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                  </Tooltip>
                </Box>
                <Box
                  sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}
                >
                  <Typography
                    variant="body2"
                    component="code"
                    sx={{
                      fontFamily: "monospace",
                      bgcolor: "background.paper",
                      p: 1,
                      borderRadius: 1,
                      flexGrow: 1,
                    }}
                  >
                    {joinUrlParts(generateEndpointUrl("/ai/", llm.attributes.name), "v1")}
                  </Typography>
                  <IconButton
                    onClick={() =>
                      copyToClipboard(
                        joinUrlParts(generateEndpointUrl("/ai/", llm.attributes.name), "v1"),
                      )
                    }
                    size="small"
                  >
                    <ContentCopyIcon />
                  </IconButton>
                </Box>
              </Box>

              {/* Anthropic Messages Endpoint (Bedrock only) */}
              {llm.attributes.vendor === "bedrock" && (
                <>
                  <Typography
                    variant="subtitle1"
                    sx={{
                      fontWeight: "bold",
                      mt: 2,
                      mb: 1,
                    }}
                  >
                    Anthropic-Compatible Endpoint
                  </Typography>
                  <Typography variant="body2" sx={{ mb: 2 }}>
                    Use this endpoint with the native Anthropic Messages API. Set it as <code>ANTHROPIC_BASE_URL</code> and pass the app key as <code>ANTHROPIC_AUTH_TOKEN</code> (or <code>ANTHROPIC_API_KEY</code>). Requests are translated to your configured Bedrock model. <strong>Use this when</strong> the client speaks the Anthropic Messages API — Claude Code, for example — rather than the OpenAI schema.
                  </Typography>

                  <Box sx={{ display: "flex", alignItems: "center" }}>
                    <FieldLabel sx={{ minWidth: "100px" }}>Anthropic API:</FieldLabel>
                    <Box>
                      <Tooltip title="Native Anthropic Messages API (appends /v1/messages), translated to Bedrock Converse using the default model defined by the admin. Set this as ANTHROPIC_BASE_URL for Claude Code.">
                        <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                      </Tooltip>
                    </Box>
                    <Box
                      sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}
                    >
                      <Typography
                        variant="body2"
                        component="code"
                        sx={{
                          fontFamily: "monospace",
                          bgcolor: "background.paper",
                          p: 1,
                          borderRadius: 1,
                          flexGrow: 1,
                        }}
                      >
                        {generateEndpointUrl("/anthropic/", llm.attributes.name)}
                      </Typography>
                      <IconButton
                        onClick={() =>
                          copyToClipboard(
                            generateEndpointUrl("/anthropic/", llm.attributes.name),
                          )
                        }
                        size="small"
                      >
                        <ContentCopyIcon />
                      </IconButton>
                    </Box>
                  </Box>
                </>
              )}

              {/* Legacy Endpoints - Collapsible */}
              <Accordion
                sx={{
                  mt: 3,
                  boxShadow: 'none',
                  border: '1px solid',
                  borderColor: 'divider',
                  '&:before': { display: 'none' }
                }}
              >
                <AccordionSummary
                  expandIcon={<ExpandMoreIcon />}
                  sx={{
                    bgcolor: 'background.default',
                    '& .MuiAccordionSummary-content': {
                      alignItems: 'center'
                    }
                  }}
                >
                  <Typography variant="subtitle2" color="text.secondary">
                    Legacy Endpoints (Advanced)
                  </Typography>
                </AccordionSummary>
                <AccordionDetails>
                  <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
                    These endpoints require you to manually specify whether your request is streaming or non-streaming. Prefer the vendor-native endpoint above, which routes both automatically; these remain only for existing integrations.
                  </Typography>

                  <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                    <Box sx={{ display: "flex", alignItems: "center" }}>
                      <FieldLabel sx={{ minWidth: "100px" }}>REST API:</FieldLabel>
                      <Box>
                        <Tooltip title="This endpoint proxies directly upstream to the vendor using your settings for non-streaming requests only">
                          <HelpOutlineIcon
                            sx={{ color: "text.secondary", mr: 1 }}
                          />
                        </Tooltip>
                      </Box>
                      <Box
                        sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}
                      >
                        <Typography
                          variant="body2"
                          component="code"
                          sx={{
                            fontFamily: "monospace",
                            bgcolor: "background.paper",
                            p: 1,
                            borderRadius: 1,
                            flexGrow: 1,
                          }}
                        >
                          {generateVendorEndpointURL("/llm/rest/", llm)}
                        </Typography>
                        <IconButton
                          onClick={() =>
                            copyToClipboard(
                              generateVendorEndpointURL("/llm/rest/", llm)
                            )
                          }
                          size="small"
                        >
                          <ContentCopyIcon />
                        </IconButton>
                      </Box>
                    </Box>

                    <Box sx={{ display: "flex", alignItems: "center" }}>
                      <FieldLabel sx={{ minWidth: "100px" }}>
                        STREAM API:
                      </FieldLabel>
                      <Box>
                        <Tooltip title="This endpoint proxies directly upstream to the vendor's streaming API for streaming requests only">
                          <HelpOutlineIcon
                            sx={{ color: "text.secondary", mr: 1 }}
                          />
                        </Tooltip>
                      </Box>
                      <Box
                        sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}
                      >
                        <Typography
                          variant="body2"
                          component="code"
                          sx={{
                            fontFamily: "monospace",
                            bgcolor: "background.paper",
                            p: 1,
                            borderRadius: 1,
                            flexGrow: 1,
                          }}
                        >
                          {generateVendorEndpointURL("/llm/stream/", llm)}
                        </Typography>
                        <IconButton
                          onClick={() =>
                            copyToClipboard(
                              generateVendorEndpointURL(
                                "/llm/stream/",
                                llm
                              ),
                            )
                          }
                          size="small"
                        >
                          <ContentCopyIcon />
                        </IconButton>
                      </Box>
                    </Box>
                  </Box>
                </AccordionDetails>
              </Accordion>
            </CardContent>
          </Card>
        ))}
      </Paper>

      <Paper sx={{ p: 3, mt: 3 }}>
        <SectionTitle>Data source access details</SectionTitle>
        {appDatasources.length > 0 ? (
          appDatasources.map((datasource) => (
            <Card key={datasource.id} sx={{ mb: 3 }}>
              <CardContent>
                <Typography variant="h6">{datasource.attributes.name}</Typography>
                <Typography variant="body2" color="text.secondary" mb={2}>
                  {datasource.attributes.short_description || "No description available"}
                </Typography>

                <Typography
                  variant="subtitle1"
                  sx={{
                    fontWeight: "bold",
                    mt: 2,
                    mb: 1,
                  }}
                >
                  Endpoint
                </Typography>
                <Typography variant="body2" sx={{ mb: 2 }}>
                  Use the following URL to search this data source.
                </Typography>

                <Box sx={{ display: "flex", alignItems: "center" }}>
                  <FieldLabel sx={{ minWidth: "100px" }}>Search API:</FieldLabel>
                  <Box>
                    <Tooltip title="Send a POST request with a JSON body containing 'query' and 'n' fields to search this data source">
                      <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                    </Tooltip>
                  </Box>
                  <Box sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}>
                    <Typography
                      variant="body2"
                      component="code"
                      sx={{
                        fontFamily: "monospace",
                        bgcolor: "background.paper",
                        p: 1,
                        borderRadius: 1,
                        flexGrow: 1,
                      }}
                    >
                      {generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name)}
                    </Typography>
                    <IconButton
                      onClick={() =>
                        copyToClipboard(
                          generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name)
                        )
                      }
                      size="small"
                    >
                      <ContentCopyIcon />
                    </IconButton>
                  </Box>
                </Box>

                <Accordion
                  sx={{
                    mt: 3,
                    boxShadow: 'none',
                    border: '1px solid',
                    borderColor: 'divider',
                    '&:before': { display: 'none' }
                  }}
                >
                  <AccordionSummary
                    expandIcon={<ExpandMoreIcon />}
                    sx={{
                      bgcolor: 'background.default',
                      '& .MuiAccordionSummary-content': {
                        alignItems: 'center'
                      }
                    }}
                  >
                    <Typography variant="subtitle2" color="text.secondary">
                      Additional Endpoints
                    </Typography>
                  </AccordionSummary>
                  <AccordionDetails>
                    <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
                      These endpoints provide advanced datasource capabilities including vector search, metadata filtering, and embedding generation.
                    </Typography>

                    <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                      <Box sx={{ display: "flex", alignItems: "center" }}>
                        <FieldLabel sx={{ minWidth: "140px" }}>Vector Search:</FieldLabel>
                        <Box>
                          <Tooltip title="POST a JSON body with an 'embedding' vector array, optional 'n' (max results) and 'similarity_threshold' to perform similarity search using a pre-computed embedding">
                            <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                          </Tooltip>
                        </Box>
                        <Box sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}>
                          <Typography
                            variant="body2"
                            component="code"
                            sx={{
                              fontFamily: "monospace",
                              bgcolor: "background.paper",
                              p: 1,
                              borderRadius: 1,
                              flexGrow: 1,
                            }}
                          >
                            {generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name) + "/vector"}
                          </Typography>
                          <IconButton
                            onClick={() =>
                              copyToClipboard(
                                generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name) + "/vector"
                              )
                            }
                            size="small"
                          >
                            <ContentCopyIcon />
                          </IconButton>
                        </Box>
                      </Box>

                      <Box sx={{ display: "flex", alignItems: "center" }}>
                        <FieldLabel sx={{ minWidth: "140px" }}>Metadata Query:</FieldLabel>
                        <Box>
                          <Tooltip title="POST a JSON body with a 'filter' object (key-value pairs), optional 'filter_mode' (AND/OR), 'limit' and 'offset' for paginated metadata-only queries">
                            <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                          </Tooltip>
                        </Box>
                        <Box sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}>
                          <Typography
                            variant="body2"
                            component="code"
                            sx={{
                              fontFamily: "monospace",
                              bgcolor: "background.paper",
                              p: 1,
                              borderRadius: 1,
                              flexGrow: 1,
                            }}
                          >
                            {generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name) + "/metadata"}
                          </Typography>
                          <IconButton
                            onClick={() =>
                              copyToClipboard(
                                generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name) + "/metadata"
                              )
                            }
                            size="small"
                          >
                            <ContentCopyIcon />
                          </IconButton>
                        </Box>
                      </Box>

                      <Box sx={{ display: "flex", alignItems: "center" }}>
                        <FieldLabel sx={{ minWidth: "140px" }}>Embeddings:</FieldLabel>
                        <Box>
                          <Tooltip title="POST a JSON body with a 'texts' array (max 100 items) to generate embedding vectors without storing them">
                            <HelpOutlineIcon sx={{ color: "text.secondary", mr: 1 }} />
                          </Tooltip>
                        </Box>
                        <Box sx={{ flexGrow: 1, display: "flex", alignItems: "center" }}>
                          <Typography
                            variant="body2"
                            component="code"
                            sx={{
                              fontFamily: "monospace",
                              bgcolor: "background.paper",
                              p: 1,
                              borderRadius: 1,
                              flexGrow: 1,
                            }}
                          >
                            {generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name) + "/embeddings"}
                          </Typography>
                          <IconButton
                            onClick={() =>
                              copyToClipboard(
                                generateDatasourceEndpointUrl("/datasource/", datasource.attributes.name) + "/embeddings"
                              )
                            }
                            size="small"
                          >
                            <ContentCopyIcon />
                          </IconButton>
                        </Box>
                      </Box>
                    </Box>
                  </AccordionDetails>
                </Accordion>
              </CardContent>
            </Card>
          ))
        ) : (
          <Typography variant="body1">No data sources associated with this app.</Typography>
        )}
      </Paper>

      <Paper sx={{ p: 3, mt: 3 }}>
        {/* Tools reached over MCP and Tyk-served MCP servers go into the same
            MCP client, so they are described together, each labelled with who
            serves it and which credential it takes. */}
        {(appTools.some((tool) => toolMcpEnabled(tool.attributes)) || (app.attributes.mcp_servers || []).length > 0) && (
          <>
            <SectionTitle>Connect via MCP</SectionTitle>
            <AppMCPConnect
              appId={id}
              credential={app.attributes.credential}
              showSecret={showSecret}
              tools={appTools}
              mcpServers={app.attributes.mcp_servers || []}
              toolBaseUrl={toolDisplayUrl}
              status={status}
            />
          </>
        )}
        <SectionTitle>Tool Access Details</SectionTitle>
        <AppToolAccess tools={appTools} toolBaseUrl={toolDisplayUrl} />
      </Paper>

      <Dialog
        open={deleteDialogOpen}
        onClose={handleDeleteCancel}
        aria-labelledby="alert-dialog-title"
        aria-describedby="alert-dialog-description"
      >
        <DialogTitle id="alert-dialog-title">{"Confirm Deletion"}</DialogTitle>
        <DialogContent>
          <DialogContentText id="alert-dialog-description">
            Are you sure you want to delete the app "{app.attributes.name}"?
            This action cannot be undone.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={handleDeleteCancel}>Cancel</Button>
          <DangerButton onClick={handleDeleteConfirm} color="error" autoFocus>
            Delete
          </DangerButton>
        </DialogActions>
      </Dialog>
    </Box>
  );
};

export default AppDetailView;
