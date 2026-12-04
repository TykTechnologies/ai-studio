import GovernedMetadataSummary from "../metadata/GovernedMetadataSummary";
import Section from "../common/Section";
import AuthPluginsSection from "../common/AuthPluginsSection";
import { EndpointTokenAuthSummary } from "../token-auth/EndpointTokenAuthSection";
import { useIsEnterprise } from "../../context/EditionContext";
import { P } from "../../rbac/permissions";
import Can from "../rbac/Can";
import UsedBySection from "../common/UsedBySection";
import PrivacyLevelChip from "../common/privacy/PrivacyLevelChip";
import ToolAccessMethods from "./ToolAccessMethods";
import React, { useState, useEffect } from "react";
import { useParams, useNavigate } from "react-router-dom";
import apiClient from "../../utils/apiClient";
import {
  Typography,
  CircularProgress,
  Box,
  Grid,
  List,
  ListItem,
  ListItemText,
  Paper
} from "@mui/material";
import EditIcon from "@mui/icons-material/Edit";
import ArrowBackIcon from "@mui/icons-material/ArrowBack";
import DataUsageIcon from "@mui/icons-material/DataUsage";
import FiberManualRecordIcon from "@mui/icons-material/FiberManualRecord";
import { Line, Bar } from "react-chartjs-2";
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
  Filler,
} from "chart.js";
import "chartjs-adapter-date-fns";
import {
  SecondaryLinkButton,
  TitleBox,
  ContentBox,
  FieldLabel,
  FieldValue,
  PrimaryButton,
} from "../../styles/sharedStyles";
import DateRangePicker from "../common/DateRangePicker";
import { styled } from "@mui/material/styles";
import { ManagedBadge, ManagedLock, ExternalIdField, useManagedDetail } from "../common/ExternallyManaged";

ChartJS.register(
  CategoryScale,
  LinearScale,
  PointElement,
  LineElement,
  BarElement,
  Title,
  ChartTooltip,
  Legend,
  TimeScale,
  Filler,
);

const NoDataMessage = ({ message }) => (
  <Box
    display="flex"
    flexDirection="column"
    alignItems="center"
    justifyContent="center"
    height="100%"
    minHeight="200px"
  >
    <DataUsageIcon sx={{ fontSize: 60, color: "text.secondary", mb: 2 }} />
    <Typography variant="body1" color="text.secondary">
      {message}
    </Typography>
  </Box>
);

const ChartPaper = styled(Paper)(({ theme }) => ({
  backgroundColor: theme.palette.background.paper,
  borderRadius: theme.shape.borderRadius * 3,
  border: `1px solid rgba(0, 0, 0, 0.12)`,
  boxShadow: "none",
  overflow: "hidden",
  padding: theme.spacing(3),
  paddingBottom: theme.spacing(6),
  height: 450,
}));

const ToolDetails = () => {
  const isEnterprise = useIsEnterprise();
  const [tool, setTool] = useState(null);
  const [operations, setOperations] = useState([]);
  const [loading, setLoading] = useState(true);
  const [toolUsageData, setToolUsageData] = useState(null);
  const [toolOperationsUsageData, setToolOperationsUsageData] = useState(null);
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

  useEffect(() => {
    fetchToolDetails();
    fetchToolOperations();
    fetchToolAnalytics();
  }, [id, startDate, endDate]);

  const fetchToolDetails = async () => {
    try {
      const response = await apiClient.get(`/tools/${id}`);
      setTool(response.data.data);
      setLoading(false);
    } catch (error) {
      console.error("Error fetching tool details", error);
      setLoading(false);
    }
  };

  const fetchToolOperations = async () => {
    try {
      const response = await apiClient.get(`/tools/${id}/operations`);
      setOperations(response.data.data.operations);
    } catch (error) {
      console.error("Error fetching tool operations", error);
    }
  };

  const fetchToolAnalytics = async () => {
    try {
      const response = await apiClient.get(`/analytics/tool-operations-usage-over-time`, {
        params: { 
          start_date: startDate, 
          end_date: endDate, 
          tool_id: id 
        },
      });
      setToolOperationsUsageData(response.data);
      setToolUsageData(null); // We no longer need the old chart data
    } catch (error) {
      console.error("Error fetching tool analytics", error);
      setToolUsageData(null);
      setToolOperationsUsageData(null);
    }
  };

  const toolOperationsChartOptions = {
    responsive: true,
    maintainAspectRatio: false,
    scales: {
      x: {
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
          text: "Usage Count",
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
        text: "Tool Operations Usage Over Time",
      },
      tooltip: {
        mode: 'index',
      },
    },
  };

  const toolOperationsChartData = {
    labels: toolOperationsUsageData?.labels || [],
    datasets: toolOperationsUsageData?.datasets?.map((dataset, index) => ({
      label: dataset.label,
      data: dataset.data,
      borderColor: `hsl(${(index * 60) % 360}, 70%, 50%)`,
      backgroundColor: `hsla(${(index * 60) % 360}, 70%, 50%, 0.5)`,
      fill: true,
    })) || [],
  };

  const handleStartDateChange = (newDate) => {
    setStartDate(newDate);
  };

  const handleEndDateChange = (newDate) => {
    setEndDate(newDate);
  };

  const { managedBy, externalId, locked: managedLocked } = useManagedDetail(tool);

  if (loading) return <CircularProgress />;
  if (!tool) return <Typography>Tool not found</Typography>;

  return (
    <>
      <TitleBox top="var(--studio-header-height)">
        <Typography variant="headingXLarge">
          Tool details
          <ManagedBadge managedBy={managedBy} />
        </Typography>
        <SecondaryLinkButton
          startIcon={<ArrowBackIcon />}
          onClick={() => navigate("/admin/tools")}
          color="inherit"
        >
          Back to tools
        </SecondaryLinkButton>
      </TitleBox>
      <ContentBox>
        <Section title="Tool Operations Usage Analytics">
          <Grid container spacing={3}>
            <Grid item xs={12}>
              <ChartPaper elevation={3}>
                <Typography variant="h6" gutterBottom>
                  Tool Operations Usage Over Time
                </Typography>
                {toolOperationsUsageData ? (
                  <Line options={toolOperationsChartOptions} data={toolOperationsChartData} />
                ) : (
                  <NoDataMessage message="No tool operations usage data available for the selected period." />
                )}
              </ChartPaper>
            </Grid>
          </Grid>
          <Box mt={2} mb={4}>
            <DateRangePicker
              startDate={startDate}
              endDate={endDate}
              onStartDateChange={handleStartDateChange}
              onEndDateChange={handleEndDateChange}
            />
          </Box>
        </Section>

        <Section title="Tool Information">
          <ExternalIdField externalId={externalId} />
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Name:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{tool.attributes.name}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Description:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{tool.attributes.description}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Privacy Level:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <PrivacyLevelChip score={tool.attributes.privacy_score} />
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Tool Type:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue data-testid="tool-type">
                {tool.attributes.tool_type === "CLIENT" ? "Client (human-in-the-loop)" : "REST API (OpenAPI)"}
              </FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Active:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              {/* Same dot idiom as the model provider page. */}
              <FieldValue data-testid="tool-active">
                <FiberManualRecordIcon
                  sx={{
                    color: tool.attributes.active ? "green" : "red",
                    verticalAlign: "middle",
                    marginRight: 1,
                  }}
                />
                {tool.attributes.active ? "Yes" : "No"}
              </FieldValue>
            </Grid>
          </Grid>
        </Section>

        {/* A client tool runs in the chat UI and has no gateway endpoint. */}
        {tool.attributes.tool_type !== "CLIENT" && (
          <Section title="Access methods">
            <ToolAccessMethods
              restEnabled={Boolean(tool.attributes.rest_access_enabled)}
              mcpEnabled={Boolean(tool.attributes.mcp_access_enabled)}
              restUrl={tool.attributes.rest_endpoint_url}
              mcpUrl={tool.attributes.mcp_endpoint_url}
            />
          </Section>
        )}

        <UsedBySection resourcePath="tools" id={id} objectLabel="tool" />

        <Section title="Authentication Details">
          <Grid container spacing={2}>
            <Grid item xs={3}>
              <FieldLabel>Auth Schema Name:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>{tool.attributes.auth_schema_name}</FieldValue>
            </Grid>
            <Grid item xs={3}>
              <FieldLabel>Auth Key:</FieldLabel>
            </Grid>
            <Grid item xs={9}>
              <FieldValue>
                {tool.attributes.auth_key ? "*".repeat(20) : "Not set"}
              </FieldValue>
            </Grid>
          </Grid>
        </Section>

        <Section title="OpenAPI Specification">
          <Grid container spacing={2}>
            <Grid item xs={12}>
              <FieldValue>
                {tool.attributes.oas_spec
                  ? "OpenAPI Specification is set"
                  : "OpenAPI Specification is not set"}
              </FieldValue>
            </Grid>
          </Grid>
        </Section>

        <Section title="Operations">
          <Grid container spacing={2}>
            <Grid item xs={12}>
              {operations.length > 0 ? (
                <List sx={{ listStyleType: "decimal", pl: 4 }}>
                  {operations.map((operation, index) => (
                    <ListItem key={index} sx={{ display: "list-item" }}>
                      <ListItemText
                        primary={
                          <Typography sx={{ fontFamily: "monospace" }}>
                            {operation}
                          </Typography>
                        }
                      />
                    </ListItem>
                  ))}
                </List>
              ) : (
                <FieldValue>No operations set for this tool.</FieldValue>
              )}
            </Grid>
          </Grid>
        </Section>

        <AuthPluginsSection
          workspaceId={tool.attributes.workspace_id}
          endpointPath="tools"
          endpointId={id}
          noun="tool (REST and MCP)"
          writePermission={P.TOOLS_WRITE}
        />

        {isEnterprise && (
          <EndpointTokenAuthSummary
            resource="tools"
            id={id}
            permission={P.TOOLS_WRITE}
            workspaceId={tool.attributes.workspace_id ?? null}
          />
        )}

        <GovernedMetadataSummary
          objectType="tool"
          values={tool.governed_metadata}
          status={tool.governed_metadata_status}
        />

        <Box mt={4} display="flex" justifyContent="flex-end">
          <Can permission={P.TOOLS_WRITE} workspaceId={tool.attributes.workspace_id}>
            <ManagedLock locked={managedLocked} managedBy={managedBy}>
              <PrimaryButton
                variant="contained"
                startIcon={<EditIcon />}
                onClick={() => navigate(`/admin/tools/edit/${id}`)}
              >
                Edit tool
              </PrimaryButton>
            </ManagedLock>
          </Can>
        </Box>
      </ContentBox>
    </>
  );
};

export default ToolDetails;
