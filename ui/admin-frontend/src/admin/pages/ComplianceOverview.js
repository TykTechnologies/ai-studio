import React, { useEffect, useState, useCallback, useRef } from "react";
import { useSearchParams } from "react-router-dom";
import apiClient from "../utils/apiClient";
import {
  Typography,
  Box,
  Tabs,
  Tab,
  Alert,
  CircularProgress,
  Button,
  Chip,
} from "@mui/material";
import { TitleBox, StyledPaper } from "../styles/sharedStyles";
import DateRangePicker from "../components/common/DateRangePicker";
import RemovedByRetention from "../components/common/RemovedByRetention";
import DownloadIcon from "@mui/icons-material/Download";
import SecurityIcon from "@mui/icons-material/Security";

import SummaryCards from "../components/compliance/SummaryCards";
import HighRiskAppsTable from "../components/compliance/HighRiskAppsTable";
import PolicyViolationsTab from "../components/compliance/PolicyViolationsTab";
import BudgetComplianceTab from "../components/compliance/BudgetComplianceTab";
import ErrorsTab from "../components/compliance/ErrorsTab";
import FilterEventsTab from "../components/compliance/FilterEventsTab";
import AppRiskModal from "../components/compliance/AppRiskModal";
import { isEnterpriseFeature, isPermissionDenied } from "../utils/apiErrors";

// FILTER_EVENTS_TAB is the Filter Events tab's index.
const FILTER_EVENTS_TAB = 3;

// PANELS are the page's data requests. Each panel loads, fails and renders
// on its own, so the slowest request no longer holds back the rest.
const PANELS = {
  summary: { url: "/compliance/summary", label: "the compliance summary" },
  highRisk: { url: "/compliance/high-risk-apps", params: { limit: 10 }, label: "high risk applications" },
  policy: { url: "/compliance/policy-violations", label: "policy violations" },
  budget: { url: "/compliance/budget-alerts", label: "budget compliance" },
  errors: { url: "/compliance/errors", label: "errors" },
};

// TAB_PANELS maps a tab index to the panel it shows. These load when their
// tab is first opened, not with the page (Filter Events loads its own data).
const TAB_PANELS = ["policy", "budget", "errors"];

// MAX_RANGE_DAYS is the API's limit on a date range, end day included
// (complianceMaxRangeDays in api/compliance_handlers.go).
const MAX_RANGE_DAYS = 366;

// rangeError says why the picker's dates (YYYY-MM-DD) cannot be applied, or
// returns null.
const rangeError = (start, end) => {
  if (!start || !end) return "Choose a start and an end date";
  const days = (Date.parse(end) - Date.parse(start)) / (24 * 60 * 60 * 1000) + 1;
  if (!(days >= 1)) return "The start date must not be after the end date";
  if (days > MAX_RANGE_DAYS) return `The date range must not exceed ${MAX_RANGE_DAYS} days`;
  return null;
};

const DAY = 24 * 60 * 60 * 1000;

// previousStart is the first day of the period before, of the same length, that
// the summary's trends compare with (GetSummary).
const previousStart = ({ start, end }) =>
  new Date(2 * Date.parse(start) - Date.parse(end) - DAY).toISOString().split("T")[0];

// chatRecordsStart is where the chat records begin that the page's figures come
// from. A budget is measured over its period as of the end of the range, or now
// when that is earlier (budgetWindow), and the longest is a month. Only the trend
// of the budget alerts can need earlier ones, as it goes by the start of the range.
const chatRecordsStart = (range) =>
  new Date(Math.min(Date.parse(previousStart(range)), Math.min(Date.parse(range.end) + DAY, Date.now()) - 31 * DAY)).toISOString();

const PERMISSION_DENIED_MESSAGE = "Your role does not include access to the compliance overview";

// PanelContent shows a panel's spinner or error, else its content.
const PanelContent = ({ panel, label, children }) => {
  if (!panel || panel.loading) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", p: 3 }}>
        <CircularProgress size={28} aria-label={`Loading ${label}`} />
      </Box>
    );
  }
  if (panel.error) {
    return <Alert severity="error">{panel.error}</Alert>;
  }
  return children(panel.data);
};

const ComplianceOverview = () => {
  // checking is true until /compliance/available answers.
  const [checking, setChecking] = useState(true);
  const [error, setError] = useState(null);
  const [isEnterpriseAvailable, setIsEnterpriseAvailable] = useState(false);

  // Date range state
  const [startDate, setStartDate] = useState(
    new Date(new Date().getTime() - 7 * 24 * 60 * 60 * 1000)
      .toISOString()
      .split("T")[0]
  );
  const [endDate, setEndDate] = useState(
    new Date().toISOString().split("T")[0]
  );
  // range is the date range the panels show: the picker's dates as of its
  // last Update (a new object each time, so Update always refreshes).
  const [range, setRange] = useState(() => ({ start: startDate, end: endDate }));
  // rangeMessage is why the picker's last Update was not applied.
  const [rangeMessage, setRangeMessage] = useState(null);

  // ?event=<id> links one compliance event (guardrail alerts and outcome
  // events carry the link): it opens the Filter Events tab with that event
  // shown open.
  const [searchParams, setSearchParams] = useSearchParams();
  const rawEvent = searchParams.get("event");
  const linkedEvent = rawEvent && /^[1-9][0-9]{0,9}$/.test(rawEvent) ? rawEvent : null;

  // Tab state
  const [activeTab, setActiveTab] = useState(linkedEvent ? FILTER_EVENTS_TAB : 0);
  useEffect(() => {
    if (linkedEvent) setActiveTab(FILTER_EVENTS_TAB);
  }, [linkedEvent]);
  const closeLinkedEvent = useCallback(() => {
    const next = new URLSearchParams(searchParams);
    next.delete("event");
    setSearchParams(next, { replace: true });
  }, [searchParams, setSearchParams]);

  // Panel states: { data, loading, error } by PANELS key.
  const [panels, setPanels] = useState({});
  // seq numbers each panel's requests so a slower, older response (from
  // before a date change) cannot overwrite a newer one.
  const seq = useRef({});
  // loadedFor is the range each panel was last fetched for.
  const loadedFor = useRef({});

  // Modal state
  const [selectedAppId, setSelectedAppId] = useState(null);
  const [modalOpen, setModalOpen] = useState(false);

  // Check if enterprise features are available
  useEffect(() => {
    const checkEnterprise = async () => {
      try {
        const response = await apiClient.get("/compliance/available");
        setIsEnterpriseAvailable(response.data.available);
      } catch (err) {
        setError("Failed to check enterprise availability");
      } finally {
        setChecking(false);
      }
    };
    checkEnterprise();
  }, []);

  const loadPanel = useCallback(async (key, forRange) => {
    const { url, params: extra, label } = PANELS[key];
    const id = (seq.current[key] || 0) + 1;
    seq.current[key] = id;
    loadedFor.current[key] = forRange;
    setPanels((prev) => ({ ...prev, [key]: { data: null, loading: true, error: null } }));

    try {
      const response = await apiClient.get(url, {
        params: { start_date: forRange.start, end_date: forRange.end, ...extra },
      });
      if (seq.current[key] !== id) return;
      setPanels((prev) => ({ ...prev, [key]: { data: response.data, loading: false, error: null } }));
    } catch (err) {
      if (seq.current[key] !== id) return;
      // A failed panel is fetched again when its tab is next opened.
      loadedFor.current[key] = null;
      if (isEnterpriseFeature(err)) {
        setIsEnterpriseAvailable(false);
      }
      const message = isPermissionDenied(err) ? PERMISSION_DENIED_MESSAGE : `Failed to load ${label}`;
      setPanels((prev) => ({ ...prev, [key]: { data: null, loading: false, error: message } }));
    }
  }, []);

  // The summary cards and the high risk table load with the page and on
  // every date range update.
  useEffect(() => {
    if (!isEnterpriseAvailable) return;
    loadPanel("summary", range);
    loadPanel("highRisk", range);
  }, [isEnterpriseAvailable, range, loadPanel]);

  // The open tab's data loads when the tab is first opened, and again when
  // the date range changes while it is open; other tabs catch up when opened.
  useEffect(() => {
    const key = TAB_PANELS[activeTab];
    if (!isEnterpriseAvailable || !key || loadedFor.current[key] === range) return;
    loadPanel(key, range);
  }, [isEnterpriseAvailable, activeTab, range, loadPanel]);

  const handleDateChange = () => {
    const message = rangeError(startDate, endDate);
    setRangeMessage(message);
    if (message) return;
    setRange({ start: startDate, end: endDate });
  };

  const handleTabChange = (event, newValue) => {
    setActiveTab(newValue);
  };

  const handleAppClick = (appId) => {
    setSelectedAppId(appId);
    setModalOpen(true);
  };

  const handleModalClose = () => {
    setModalOpen(false);
    setSelectedAppId(null);
  };

  const handleExport = async (view) => {
    try {
      const response = await apiClient.get("/compliance/export", {
        params: {
          start_date: range.start,
          end_date: range.end,
          view: view,
        },
        responseType: "blob",
      });

      const url = window.URL.createObjectURL(new Blob([response.data]));
      const link = document.createElement("a");
      link.href = url;
      link.setAttribute("download", `compliance_${view}_${range.start}_${range.end}.csv`);
      document.body.appendChild(link);
      link.click();
      link.remove();
    } catch (err) {
      console.error("Export failed:", err);
    }
  };

  const getExportView = () => {
    const views = ["policy", "budget", "errors", "events"];
    return views[activeTab] || "policy";
  };

  // A failed availability check shows its error below, not the Enterprise
  // notice.
  if (!isEnterpriseAvailable && !checking && !error) {
    return (
      <Box sx={{ p: 3 }}>
        <TitleBox top="var(--studio-header-height)">
          <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
            <SecurityIcon sx={{ fontSize: 32 }} />
            <Typography variant="headingXLarge">Compliance Overview</Typography>
          </Box>
        </TitleBox>
        <Box sx={{ p: 3 }}>
          <Alert severity="info" sx={{ mb: 3 }}>
            <Typography variant="h6" gutterBottom>
              Enterprise Feature
            </Typography>
            <Typography>
              The Compliance Overview dashboard is an Enterprise Edition feature that provides:
            </Typography>
            <ul>
              <li>Real-time access anomaly detection</li>
              <li>Policy violation tracking</li>
              <li>Budget compliance monitoring</li>
              <li>Risk scoring for applications</li>
              <li>CSV export capabilities</li>
            </ul>
            <Typography sx={{ mt: 2 }}>
              Visit{" "}
              <a href="https://tyk.io/ai-studio/pricing" target="_blank" rel="noopener noreferrer">
                tyk.io/ai-studio/pricing
              </a>{" "}
              for more information.
            </Typography>
          </Alert>
        </Box>
      </Box>
    );
  }

  return (
    <Box>
      <TitleBox top="var(--studio-header-height)">
        <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
          <SecurityIcon sx={{ fontSize: 32 }} />
          <Typography variant="headingXLarge">Compliance Overview</Typography>
          <Chip label="Enterprise" color="primary" size="small" />
        </Box>
        <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
          <DateRangePicker
            startDate={startDate}
            endDate={endDate}
            onStartDateChange={setStartDate}
            onEndDateChange={setEndDate}
            onUpdate={handleDateChange}
            updateMode="manual"
            label=""
          />
          <Button
            variant="outlined"
            startIcon={<DownloadIcon />}
            onClick={() => handleExport(getExportView())}
            disabled={checking}
          >
            Export CSV
          </Button>
        </Box>
      </TitleBox>
      {rangeMessage && (
        <Alert severity="warning" sx={{ mx: 3, mt: 2 }}>
          {rangeMessage}
        </Alert>
      )}

      {checking ? (
        <Box sx={{ display: "flex", justifyContent: "center", p: 5 }}>
          <CircularProgress />
        </Box>
      ) : error ? (
        <Box sx={{ p: 3 }}>
          <Alert severity="error">{error}</Alert>
        </Box>
      ) : (
        <Box sx={{ p: 3 }}>
          <RemovedByRetention
            from={{
              llm_chat_records: chatRecordsStart(range),
              proxy_logs: previousStart(range),
              compliance_events: previousStart(range),
            }}
            sx={{ mb: 3 }}
          >
            {`This page covers ${range.start} to ${range.end}, its trends compare with the days from ${previousStart(range)} on, and budgets count from the start of their budget period, so figures and trends can be incomplete.`}
          </RemovedByRetention>

          {/* Summary Cards */}
          <PanelContent panel={panels.summary} label={PANELS.summary.label}>
            {(summary) => <SummaryCards summary={summary} />}
          </PanelContent>

          {/* High Risk Apps */}
          <StyledPaper sx={{ mt: 3, p: 3 }}>
            <Typography variant="h6" gutterBottom>
              High Risk Applications
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
              Applications with compliance issues that require attention
            </Typography>
            <PanelContent panel={panels.highRisk} label={PANELS.highRisk.label}>
              {(apps) => <HighRiskAppsTable apps={apps || []} onAppClick={handleAppClick} />}
            </PanelContent>
          </StyledPaper>

          {/* Tabbed Detail Views */}
          <StyledPaper sx={{ mt: 3 }}>
            <Tabs
              value={activeTab}
              onChange={handleTabChange}
              sx={{ borderBottom: 1, borderColor: "divider" }}
            >
              <Tab label="Policy Violations" />
              <Tab label="Budget Compliance" />
              <Tab label="Errors" />
              <Tab label="Filter Events" />
            </Tabs>

            <Box sx={{ p: 3 }}>
              {activeTab === 0 && (
                <PanelContent panel={panels.policy} label={PANELS.policy.label}>
                  {(data) => <PolicyViolationsTab data={data} onAppClick={handleAppClick} startDate={range.start} endDate={range.end} />}
                </PanelContent>
              )}
              {activeTab === 1 && (
                <PanelContent panel={panels.budget} label={PANELS.budget.label}>
                  {(data) => <BudgetComplianceTab data={data} />}
                </PanelContent>
              )}
              {activeTab === 2 && (
                <PanelContent panel={panels.errors} label={PANELS.errors.label}>
                  {(data) => <ErrorsTab data={data} />}
                </PanelContent>
              )}
              {activeTab === FILTER_EVENTS_TAB && (
                <FilterEventsTab startDate={range.start} endDate={range.end} eventId={linkedEvent} onCloseEvent={closeLinkedEvent} />
              )}
            </Box>
          </StyledPaper>
        </Box>
      )}

      {/* App Risk Modal */}
      <AppRiskModal
        open={modalOpen}
        onClose={handleModalClose}
        appId={selectedAppId}
        startDate={range.start}
        endDate={range.end}
      />
    </Box>
  );
};

export default ComplianceOverview;
