import React, { useEffect, useState, useMemo, useRef } from "react";
import { Link as RouterLink, useSearchParams } from "react-router-dom";
import apiClient from "../utils/apiClient";
import { formatBudgetDisplay } from "../utils/budgetFormatter";

import {
  Typography,
  Grid,
  Paper,
  Box,
  Stack,
  Divider,
  Table,
  TableBody,
  TableCell,
  TableContainer,
  TableHead,
  TableRow,
  ToggleButton,
  ToggleButtonGroup,
  Chip,
} from "@mui/material";
import {
  PrimaryButton,
  StyledPaper,
  TitleBox,
} from "../styles/sharedStyles";
import { MemoizedLineChart, MemoizedBarChart } from "../components/common/MemoizedChart";
import DateRangePicker from "../components/common/DateRangePicker";
import ModelPerformancePanel from "../components/performance/ModelPerformancePanel";
import { styled } from "@mui/material/styles";

import AddIcon from "@mui/icons-material/Add";
import CloseIcon from "@mui/icons-material/Close";
import CircularProgress from "@mui/material/CircularProgress";
import DataUsageIcon from "@mui/icons-material/DataUsage";
import ChatRoomWizard from "../components/wizards/ChatRoomWizard";
import MCPTrafficPanel from "../components/mcp-analytics/MCPTrafficPanel";
import useTykMCPEnabled from "../components/mcp-analytics/useTykMCPEnabled";

import {
  Chart as ChartJS,
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  BarElement,
  Title,
  Tooltip,
  Legend,
  Filler,
} from "chart.js";
import IconButton from "@mui/material/IconButton";
import { listAll } from "../utils/listAll";
import TeamCostsTable from "../components/dashboard/TeamCostsTable";
import DecisionUsagePanel from "../components/dashboard/DecisionUsagePanel";
import ServiceTierUsagePanel from "../components/dashboard/ServiceTierUsagePanel";

ChartJS.register(
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  BarElement,
  Title,
  Tooltip,
  Legend,
  Filler,
);

// The Dashboard's analytics calls: chart key, endpoint, the params it takes
// ("typed": range and interaction type, "range", "scoped": range and the
// link's App or LLM) and the value its chart holds without data.
const analyticsCalls = [
  ["chats", "/analytics/chat-records-per-day", "typed", null],
  ["cost", "/analytics/cost-analysis", "typed", {}],
  ["models", "/analytics/most-used-llm-models", "typed", null],
  ["tools", "/analytics/tool-usage-statistics", "typed", null],
  ["users", "/analytics/unique-users-per-day", "typed", null],
  ["budget", "/analytics/budget-usage", "range", []],
  ["tokens", "/analytics/usage", "scoped", null],
];
const allAnalyticsPending = Object.fromEntries(analyticsCalls.map(([key]) => [key, true]));

// While its analytics call is still out, a chart shows a spinner rather
// than "no data".
const NoDataMessage = ({ message, loading }) => loading ? (
  <Box
    display="flex"
    alignItems="center"
    justifyContent="center"
    height="100%"
    data-testid="analytics-loading"
  >
    <CircularProgress size={32} />
  </Box>
) : (
  <Box
    display="flex"
    flexDirection="column"
    alignItems="center"
    justifyContent="center"
    height="100%"
  >
    <DataUsageIcon sx={{ fontSize: 60, color: "text.secondary", mb: 2 }} />
    <Typography variant="body1" color="text.secondary">
      {message}
    </Typography>
  </Box>
);

const GetStartedWidget = ({ openChatRoomWizard, onClose }) => (
  <Box
    sx={{
      display: "flex",
      flexDirection: "column",
      alignItems: "center",
      justifyContent: "center",
      height: "100%",
      textAlign: "center",
      p: 4,
      m: 4,
      boxShadow: (theme) => theme.shadows[4],
      borderRadius: (theme) => theme.shape.borderRadius,
      position: "relative",
    }}
  >
    <IconButton
      onClick={onClose}
      sx={{
        position: "absolute",
        top: 8,
        right: 8,
      }}
    >
      <CloseIcon />
    </IconButton>
    <Typography variant="h4" gutterBottom>
      Get started with your first smart chat room
    </Typography>
    <Typography variant="body1" paragraph>
      Chat rooms enable non-technical users to benefit from the full power of AI
      in your organisation, safely and securely.
    </Typography>
    <PrimaryButton
      variant="contained"
      onClick={openChatRoomWizard}
      startIcon={<AddIcon />}
    >
      Create Chat Room
    </PrimaryButton>
  </Box>
);

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const ID = /^[1-9]\d*$/;

/**
 * The deep-link params of the page (a spend anomaly's analytics link):
 * start_date and end_date (YYYY-MM-DD) set the range, and app_id or llm_id
 * scope the token usage chart. Malformed values are ignored.
 */
export const analyticsLinkParams = (sp) => {
  const get = (k) => (sp.get(k) || "").trim();
  const out = { startDate: "", endDate: "", appId: "", llmId: "" };
  if (DATE.test(get("start_date")) && DATE.test(get("end_date")) && get("start_date") <= get("end_date")) {
    out.startDate = get("start_date");
    out.endDate = get("end_date");
  }
  if (ID.test(get("app_id"))) out.appId = get("app_id");
  else if (ID.test(get("llm_id"))) out.llmId = get("llm_id");
  return out;
};

// Defined once, outside Dashboard: a styled component made during render is
// a new type each render, which remounts everything inside it (the
// self-loading panels refetched on every analytics answer).
const StyledSectionTitle = styled(Box)(({ theme }) => ({
  marginBottom: theme.spacing(3),
  padding: theme.spacing(2),
  backgroundColor: theme.palette.background.default,
  borderRadius: theme.shape.borderRadius,
  border: `1px solid ${theme.palette.primary.main}`,
}));

const StyledTitle = styled(Typography)(({ theme }) => ({
  fontWeight: "bold",
  color: theme.palette.text.primary,
  marginBottom: theme.spacing(1),
}));

const StyledHelpText = styled(Typography)(({ theme }) => ({
  color: theme.palette.text.secondary,
}));

const StyledLink = styled(RouterLink)(({ theme }) => ({
  color: "inherit",
  textDecoration: "none",
  cursor: "pointer",
  "&:hover": {
    textDecoration: "underline",
  }
}));

const SectionTitle = ({ title, helpText }) => (
  <StyledSectionTitle>
    <StyledTitle variant="h5" gutterBottom>
      {title}
    </StyledTitle>
    <StyledHelpText variant="body2">{helpText}</StyledHelpText>
  </StyledSectionTitle>
);

const ChartPaper = styled(Paper)(({ theme }) => ({
  backgroundColor: theme.palette.background.paper,
  borderRadius: theme.shape.borderRadius * 3,
  border: `1px solid rgba(0, 0, 0, 0.12)`,
  boxShadow: "none",
  overflow: "hidden",
  padding: theme.spacing(3),
  paddingBottom: theme.spacing(6), // Increased bottom padding
  height: 450, // Increased height to accommodate the extra padding
}));

const StyledTableCell = styled(TableCell)(({ theme }) => ({
  "&.MuiTableCell-head": {
    backgroundColor: theme.palette.background.neutralDefault,
    fontFamily: 'Inter-Semibold',
    color: theme.palette.text.primary,
    borderBottom: `1px solid ${theme.palette.border.neutralDefault}`
  },
  color: theme.palette.text.primary,
  borderBottom: `1px solid ${theme.palette.border.neutralDefault}`
}));

const StyledTableRow = styled(TableRow)(({ theme }) => ({
  "&:nth-of-type(odd)": {
    backgroundColor: "transparent"
  },
  "& td": {
    borderBottom: `1px solid ${theme.palette.border.neutralDefault}`
  },
  "&:hover": {
    backgroundColor: theme.palette.background.secondaryExtraLight
  }
}));

const Dashboard = () => {
  const [searchParams, setSearchParams] = useSearchParams();
  const link = useMemo(() => analyticsLinkParams(searchParams), [searchParams]);
  const [isWizardOpen, setIsWizardOpen] = useState(false);
  const [isChatRoomWizardOpen, setIsChatRoomWizardOpen] = useState(false);

  const openChatRoomWizard = () => {
    setIsChatRoomWizardOpen(true);
  };

  const closeChatRoomWizard = () => {
    setIsChatRoomWizardOpen(false);
    fetchData();
  };

  const [chatData, setChatData] = useState(null);
  const [costData, setCostData] = useState({});
  const [llmModelData, setLLMModelData] = useState(null);
  const [toolUsageData, setToolUsageData] = useState(null);
  const [userActivityData, setUserActivityData] = useState(null);
  const [budgetUsageData, setBudgetUsageData] = useState([]);
  const [tokenUsageData, setTokenUsageData] = useState(null);

  const [llms, setLLMs] = useState([]);
  const [llmsLoading, setLLMsLoading] = useState(true);
  const [chats, setChats] = useState([]);
  const [chatsLoading, setChatsLoading] = useState(true);
  // The analytics calls can take far longer than the lists on a big
  // database (budget-usage: 44 s on 10M records, midsommar-clean-yve1.80),
  // so the page and the panels that load their own data (Model
  // performance, MCP traffic, team costs) don't wait for them, and each
  // chart shows its data as its own call answers. A run starts from an
  // effect after the lists render, so the panels' requests go out first
  // (HTTP/1.1 allows 6 connections a host). A new run aborts the one
  // before and ignores its late answers.
  const [analyticsRun, setAnalyticsRun] = useState(0);
  const [analyticsPending, setAnalyticsPending] = useState(allAnalyticsPending);
  const listRun = useRef(0);
  // Update waits for the current load: an aborted call's query still runs
  // on the server (midsommar-clean-7hvz.4), so presses mid-load would stack
  // 44 s queries.
  const analyticsBusy = Object.values(analyticsPending).some(Boolean);

  const [showGetStartedWidget, setShowGetStartedWidget] = useState(true);

  const hideGetStartedWidget = () => {
    setShowGetStartedWidget(false);
    localStorage.setItem("hideGetStartedWidget", "true");
  };

  const [startDate, setStartDate] = useState(
    () =>
      link.startDate ||
      new Date(new Date().getTime() - 7 * 24 * 60 * 60 * 1000)
        .toISOString()
        .split("T")[0],
  );
  const [endDate, setEndDate] = useState(
    () => link.endDate || new Date().toISOString().split("T")[0],
  );
  const [interactionType, setInteractionType] = useState(null);

  // The MCP traffic and Model performance panels follow the applied range,
  // not every keystroke.
  const [appliedRange, setAppliedRange] = useState({ startDate, endDate });
  const tykMCPEnabled = useTykMCPEnabled();

  const handleInteractionTypeChange = (event, newValue) => {
    setInteractionType(newValue);
  };

  // Refetches when the App or LLM scope of a deep link is cleared.
  useEffect(() => {
    fetchData();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [link.appId, link.llmId]);

  const clearLinkScope = () => {
    const next = new URLSearchParams(searchParams);
    next.delete("app_id");
    next.delete("llm_id");
    setSearchParams(next, { replace: true });
  };

  useEffect(() => {
    const hideGetStarted =
      localStorage.getItem("hideGetStartedWidget") === "true";
    const shouldShowWidget = !hideGetStarted && chats.length === 0;
    setShowGetStartedWidget(shouldShowWidget);
  }, [chats.length]);

  // State setters (stable) of each analytics chart, by analyticsCalls key.
  const analyticsSetters = {
    chats: setChatData,
    cost: setCostData,
    models: setLLMModelData,
    tools: setToolUsageData,
    users: setUserActivityData,
    budget: (d) => setBudgetUsageData(d || []),
    tokens: setTokenUsageData,
  };

  // fetchData reloads the lists, then the analytics (analyticsRun). The
  // charts drop the last load's data and show spinners (and Update is
  // disabled) from the start, not only once the lists are back.
  const fetchData = async () => {
    const run = ++listRun.current;
    setAnalyticsPending(allAnalyticsPending);
    analyticsCalls.forEach(([key, , , empty]) => analyticsSetters[key](empty));
    try {
      const [llmResponse, chatResponse] = await Promise.all([
        listAll(apiClient, "/llms"),
        listAll(apiClient, "/chats"),
      ]);
      if (run !== listRun.current) return;
      setLLMs(llmResponse.data.data || []);
      setChats(chatResponse.data.data || []);
    } catch (error) {
      if (run !== listRun.current) return;
      console.error("Error fetching data:", error);
      setLLMs([]);
      setChats([]);
    }
    setLLMsLoading(false);
    setChatsLoading(false);
    setAnalyticsRun((n) => n + 1);
  };

  useEffect(() => {
    if (analyticsRun === 0) return undefined;
    const abort = new AbortController();
    const range = { start_date: startDate, end_date: endDate };
    const params = {
      range,
      typed: { ...range, ...(interactionType && { interaction_type: interactionType }) },
      scoped: {
        ...range,
        ...(link.appId && { app_id: link.appId }),
        ...(link.llmId && { llm_id: link.llmId }),
      },
    };
    analyticsCalls.forEach(([key, url, kind, empty]) => {
      const set = analyticsSetters[key];
      apiClient
        .get(url, { params: params[kind], signal: abort.signal })
        .then((response) => {
          if (!abort.signal.aborted) set(response.data);
        })
        .catch((error) => {
          if (abort.signal.aborted) return;
          console.error(`Error fetching ${url}:`, error);
          set(empty);
        })
        .finally(() => {
          if (!abort.signal.aborted) setAnalyticsPending((p) => ({ ...p, [key]: false }));
        });
    });
    return () => abort.abort();
    // A run reads the range and scope as they are when it starts.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [analyticsRun]);

  const handleDateChange = () => {
    fetchData();
    setAppliedRange({ startDate, endDate });
  };

  const chartOptions = useMemo(() => ({
    responsive: true,
    maintainAspectRatio: false,
    plugins: {
      legend: {
        position: "top",
      },
    },
    scales: {
      y: {
        beginAtZero: true,
      },
    },
    animation: {
      duration: 750,
      animations: {
        numbers: {
          type: 'number',
          properties: ['data'],
          from: (ctx) => {
            if (ctx.type === 'data') {
              if (ctx.parsed && ctx.parsed.y !== undefined) {
                return ctx.parsed.y;
              }
              return 0;
            }
          }
        }
      }
    }
  }), []); // Empty dependency array since options never change

  // Memoize chart data creation
  const userActivityChartData = useMemo(() => {
    if (!userActivityData) return null;
    return {
      labels: userActivityData.labels,
      datasets: [
        {
          label: "Unique Users",
          data: userActivityData.data,
          borderColor: "rgb(75, 192, 192)",
          tension: 0.1,
        },
      ],
    };
  }, [userActivityData]);

  const chatInteractionsChartData = useMemo(() => {
    if (!chatData) return null;
    return {
      labels: chatData.labels,
      datasets: [
        {
          label: "Chat Interactions",
          data: chatData.data,
          borderColor: "rgb(75, 192, 192)",
          tension: 0.1,
        },
      ],
    };
  }, [chatData]);

  // Memoize random color generation to maintain consistent colors between renders
  const getRandomColor = useMemo(() => {
    const colors = {};
    return (key) => {
      if (!colors[key]) {
        const r = Math.floor(Math.random() * 255);
        const g = Math.floor(Math.random() * 255);
        const b = Math.floor(Math.random() * 255);
        colors[key] = `rgb(${r}, ${g}, ${b})`;
      }
      return colors[key];
    };
  }, []);

  const costAnalysisChartData = useMemo(() => {
    if (!costData || Object.keys(costData).length === 0) return null;

    // Filter out empty currency keys and get valid currencies
    const validCurrencyData = Object.entries(costData).filter(([currency]) => currency.trim() !== '');

    if (validCurrencyData.length === 0) return null;

    // Merge all date labels to ensure complete timeline
    const allLabels = new Set();
    validCurrencyData.forEach(([_, chartData]) => {
      chartData.labels.forEach(label => allLabels.add(label));
    });
    const sortedLabels = Array.from(allLabels).sort();

    // Create datasets with proper data alignment
    const datasets = validCurrencyData.map(([currency, chartData]) => {
      // Create a map of date to value for this currency
      const dateValueMap = {};
      chartData.labels.forEach((label, index) => {
        dateValueMap[label] = chartData.data[index];
      });

      // Fill in data array using sorted labels
      const data = sortedLabels.map(label => dateValueMap[label] || 0);

      return {
        label: `Cost (${currency})`,
        data,
        borderColor: getRandomColor(currency),
        tension: 0.1,
      };
    });

    return {
      labels: sortedLabels,
      datasets,
    };
  }, [costData, getRandomColor]);

  const llmModelsChartData = useMemo(() => {
    if (!llmModelData) return null;
    return {
      labels: llmModelData.labels,
      datasets: [
        {
          label: "LLM Models",
          data: llmModelData.data,
          backgroundColor: "rgba(75, 192, 192, 0.6)",
        },
      ],
    };
  }, [llmModelData]);

  const toolUsageChartData = useMemo(() => {
    if (!toolUsageData) return null;
    return {
      labels: toolUsageData.labels,
      datasets: [
        {
          label: "Tool Usage",
          data: toolUsageData.data,
          backgroundColor: "rgba(75, 192, 192, 0.6)",
        },
      ],
    };
  }, [toolUsageData]);

  const renderBudgetTable = (items, title) => (
    <StyledPaper elevation={3} style={{ padding: "20px", marginBottom: "20px" }}>
      <Typography variant="h6" gutterBottom>
        {title}
      </Typography>
      <TableContainer>
        <Table>
          <TableHead>
            <TableRow>
              <StyledTableCell>Name</StyledTableCell>
              <StyledTableCell align="right">Total Cost</StyledTableCell>
              <StyledTableCell align="right">Total Tokens</StyledTableCell>
              <StyledTableCell align="right">Budget</StyledTableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {items.map((item, index) => (
              <StyledTableRow key={index}>
                <StyledTableCell>
                  {item.entity_id === 0 ? (
                    <Typography>{item.name}</Typography>
                  ) : (
                    <StyledLink to={`/admin/${(item.entity_type || "").toLowerCase()}s/${item.entity_id}`}>
                      {item.name}
                    </StyledLink>
                  )}
                  {item.name !== "Tyk AI Studio Chat" && item.user_email && (
                    <Typography variant="caption" display="block" color="text.secondary" sx={{ mt: 0.5 }}>
                      {item.user_id ? (
                        <StyledLink to={`/admin/users/${item.user_id}`} sx={{ fontSize: 'inherit' }}>
                          {item.user_email}
                        </StyledLink>
                      ) : (
                        item.user_email
                      )}
                    </Typography>
                  )}
                </StyledTableCell>
                <StyledTableCell align="right">
                  ${parseFloat(item.totalCost || 0).toFixed(2)}
                </StyledTableCell>
                <StyledTableCell align="right">
                  {item.total_tokens ? item.total_tokens.toLocaleString() : '0'}
                </StyledTableCell>
                <StyledTableCell align="right">
                  {formatBudgetDisplay(item)}
                  {item.mixed_currency_spend && Object.keys(item.mixed_currency_spend).length > 0 && (
                    <Typography variant="caption" display="block" color="error" sx={{ mt: 0.5 }}>
                      Mixed currencies this period: {Object.entries(item.mixed_currency_spend)
                        .sort(([a], [b]) => a.localeCompare(b))
                        .map(([currency, amount]) => `${currency} ${parseFloat(amount).toFixed(2)}`)
                        .join(", ")}
                      {item.budget != null
                        ? ". Costs are not converted, so the budget refuses requests until the period ends."
                        : ". Costs are not converted."}
                    </Typography>
                  )}
                </StyledTableCell>
              </StyledTableRow>
            ))}
          </TableBody>
        </Table>
      </TableContainer>
    </StyledPaper>
  );

  return (
    <div>
      {llmsLoading || chatsLoading ? (
        <CircularProgress />
      ) : (
        <>
          {chats.length === 0 && showGetStartedWidget && (
            <GetStartedWidget
              openChatRoomWizard={openChatRoomWizard}
              onClose={hideGetStartedWidget}
            />
          )}

          <TitleBox top="var(--studio-header-height)">
            <Typography variant="headingXLarge">Analytics</Typography>
            <Stack direction="row" spacing={2} alignItems="center">
              <Box display="flex" alignItems="center" gap={2}>
                <DateRangePicker
                  startDate={startDate}
                  endDate={endDate}
                  onStartDateChange={setStartDate}
                  onEndDateChange={setEndDate}
                  onUpdate={handleDateChange}
                  updateMode="manual"
                  updating={analyticsBusy}
                  label=""
                />
                <ToggleButtonGroup
                  value={interactionType}
                  exclusive
                  onChange={handleInteractionTypeChange}
                  size="small"
                >
                  <ToggleButton value={null}>All</ToggleButton>
                  <ToggleButton value="chat">Chat</ToggleButton>
                  <ToggleButton value="proxy">Proxy</ToggleButton>
                </ToggleButtonGroup>
              </Box>
            </Stack>
          </TitleBox>

          <Box sx={{ p: 3 }}>
            <SectionTitle
              title="Conversations"
              helpText="Overview of user engagement and chat activity"
            />
            <Grid container spacing={3}>
              <Grid item xs={12} md={6}>
                <ChartPaper elevation={3}>
                  <Typography variant="h6" gutterBottom>
                    Unique Users per Day
                  </Typography>
                  {userActivityData ? (
                    <MemoizedLineChart
                      options={chartOptions}
                      data={userActivityChartData}
                    />
                  ) : (
                    <NoDataMessage loading={analyticsPending.users} message="No user activity data available for the selected period." />
                  )}
                </ChartPaper>
              </Grid>
              <Grid item xs={12} md={6}>
                <ChartPaper elevation={3}>
                  <Typography variant="h6" gutterBottom>
                    Chat Interactions per Day
                  </Typography>
                  {chatData ? (
                    <MemoizedLineChart
                      options={chartOptions}
                      data={chatInteractionsChartData}
                    />
                  ) : (
                    <NoDataMessage loading={analyticsPending.chats} message="No chat interaction data available for the selected period." />
                  )}
                </ChartPaper>
              </Grid>
            </Grid>
          </Box>

          <Divider sx={{ my: 4 }} />

          <Box sx={{ p: 3 }}>
            <SectionTitle
              title="Cost Analysis"
              helpText="Breakdown of costs and budget utilization"
            />
            <Grid container spacing={3}>
              <Grid item xs={12}>
                <ChartPaper elevation={3}>
                  <Typography variant="h6" gutterBottom>
                    Cost Analysis by Currency {interactionType ? `(${interactionType})` : '(All)'}
                  </Typography>
                  {Object.keys(costData).length > 0 ? (
                    <MemoizedLineChart
                      options={chartOptions}
                      data={costAnalysisChartData}
                    />
                  ) : (
                    <NoDataMessage loading={analyticsPending.cost} message="No cost analysis data available for the selected period." />
                  )}
                </ChartPaper>
              </Grid>
              <Grid item xs={12}>
                <ChartPaper elevation={3}>
                  <Typography variant="h6" gutterBottom>
                    Token Usage Over Time
                  </Typography>
                  {(link.appId || link.llmId) && (
                    <Chip
                      size="small"
                      sx={{ mb: 1 }}
                      label={link.appId ? `App #${link.appId} only` : `LLM #${link.llmId} only`}
                      onDelete={clearLinkScope}
                    />
                  )}
                  {tokenUsageData ? (
                    <MemoizedLineChart
                      options={{
                        ...chartOptions,
                        plugins: {
                          ...chartOptions.plugins,
                          tooltip: {
                            mode: 'index',
                          },
                        },
                        scales: {
                          x: {
                            stacked: true,
                          },
                          y: {
                            stacked: true,
                            beginAtZero: true,
                          },
                        },
                      }}
                      data={{
                        labels: tokenUsageData.labels,
                        datasets: tokenUsageData?.datasets ? [
                          {
                            label: "Prompt Tokens",
                            data: tokenUsageData.datasets[2]?.data,
                            borderColor: "rgb(53, 162, 235)",
                            backgroundColor: "rgba(53, 162, 235, 0.5)",
                            fill: true,
                          },
                          {
                            label: "Response Tokens",
                            data: tokenUsageData.datasets[3]?.data,
                            borderColor: "rgb(75, 192, 192)",
                            backgroundColor: "rgba(75, 192, 192, 0.5)",
                            fill: true,
                          },
                          {
                            label: "Cache Write Tokens",
                            data: tokenUsageData.datasets[4]?.data,
                            borderColor: "rgb(255, 159, 64)",
                            backgroundColor: "rgba(255, 159, 64, 0.5)",
                            fill: true,
                          },
                          {
                            label: "Cache Read Tokens",
                            data: tokenUsageData.datasets[5]?.data,
                            borderColor: "rgb(153, 102, 255)",
                            backgroundColor: "rgba(153, 102, 255, 0.5)",
                            fill: true,
                          },
                        ] : [],
                      }}
                    />
                  ) : (
                    <NoDataMessage loading={analyticsPending.tokens} message="No token usage data available for the selected period." />
                  )}
                </ChartPaper>
              </Grid>

              <Grid item xs={12}>
                {Array.isArray(budgetUsageData) && budgetUsageData.length > 0 ? (
                  <>
                    {renderBudgetTable(
                      budgetUsageData.filter(item => item.entity_type === "LLM"),
                      "Model Provider Costs"
                    )}
                    {renderBudgetTable(
                      budgetUsageData
                        .filter(item => item.entity_type === "App")
                        .sort((a, b) => parseFloat(b.totalCost || 0) - parseFloat(a.totalCost || 0)),
                      "Application Costs"
                    )}
                  </>
                ) : (
                  <NoDataMessage loading={analyticsPending.budget} message="No budget usage data available." />
                )}
                <TeamCostsTable startDate={startDate} endDate={endDate} />
                <DecisionUsagePanel startDate={startDate} endDate={endDate} />
                <ServiceTierUsagePanel startDate={startDate} endDate={endDate} />
              </Grid>
            </Grid>
          </Box>

          <Divider sx={{ my: 4 }} />

          <Box sx={{ p: 3 }}>
            <SectionTitle
              title="Model and Tool Usage"
              helpText="Analysis of most used LLM models and tools"
            />
            <Grid container spacing={3}>
              <Grid item xs={12} md={6}>
                <ChartPaper elevation={3}>
                  <Typography variant="h6" gutterBottom>
                    Most Used LLM Models {interactionType ? `(${interactionType})` : '(All)'}
                  </Typography>
                  {llmModelData ? (
                    <MemoizedBarChart
                      options={chartOptions}
                      data={llmModelsChartData}
                    />
                  ) : (
                    <NoDataMessage loading={analyticsPending.models} message="No LLM model usage data available for the selected period." />
                  )}
                </ChartPaper>
              </Grid>
              <Grid item xs={12} md={6}>
                <ChartPaper elevation={3}>
                  <Typography variant="h6" gutterBottom>
                    Tool Usage Statistics
                  </Typography>
                  {toolUsageData ? (
                    <MemoizedBarChart
                      options={chartOptions}
                      data={toolUsageChartData}
                    />
                  ) : (
                    <NoDataMessage loading={analyticsPending.tools} message="No tool usage data available for the selected period." />
                  )}
                </ChartPaper>
              </Grid>
            </Grid>
          </Box>

          {/* Left out whole for users who cannot read model providers. */}
          <ModelPerformancePanel
            startDate={appliedRange.startDate}
            endDate={appliedRange.endDate}
            llmId={link.llmId}
            onClearLlm={clearLinkScope}
            frame={(panel) => (
              <>
                <Divider sx={{ my: 4 }} />
                <Box sx={{ p: 3 }} data-testid="dashboard-model-performance">
                  <SectionTitle
                    title="Model performance"
                    helpText="Latency, output speed and errors per model provider at the selected percentile"
                  />
                  <ChartPaper elevation={3} sx={{ height: "auto", pb: 3 }}>
                    {panel}
                  </ChartPaper>
                </Box>
              </>
            )}
          />

          {tykMCPEnabled && (
            <>
              <Divider sx={{ my: 4 }} />
              <Box sx={{ p: 3 }} data-testid="dashboard-mcp-traffic">
                <SectionTitle
                  title="MCP traffic"
                  helpText="Calls to MCP servers through Tyk Gateways, sent to AI Studio by Tyk Pump"
                />
                <ChartPaper elevation={3} sx={{ height: "auto", pb: 3 }}>
                  <MCPTrafficPanel startDate={appliedRange.startDate} endDate={appliedRange.endDate} />
                </ChartPaper>
              </Box>
            </>
          )}
        </>
      )}

      <ChatRoomWizard
        open={isChatRoomWizardOpen}
        onClose={closeChatRoomWizard}
        fetchData={fetchData}
      />
    </div>
  );
};

export default Dashboard;
