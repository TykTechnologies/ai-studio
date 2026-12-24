import React, { useCallback, useEffect, useState } from "react";
import { useNavigate, useParams } from "react-router-dom";
import {
  Alert,
  Box,
  Button,
  Card,
  CardContent,
  Chip,
  CircularProgress,
  Container,
  Dialog,
  DialogActions,
  DialogContent,
  DialogContentText,
  DialogTitle,
  LinearProgress,
  Tab,
  Tabs,
  Typography,
} from "@mui/material";
import { Line } from "react-chartjs-2";
import {
  CategoryScale,
  Chart as ChartJS,
  LineElement,
  LinearScale,
  PointElement,
  Tooltip as ChartTooltip,
} from "chart.js";
import KeyField from "../../components/projects/KeyField";
import AgentSetup from "../../components/connect/AgentSetup";
import { CopyableBlock } from "../../components/connect/CopyableCode";
import CopyableCode from "../../components/connect/CopyableCode";
import {
  KEY_ENV,
  anthropicSnippet,
  curlSnippet,
  gatewayBaseUrl,
  llmSlugs,
  openAIBaseUrl,
  openAISnippet,
} from "../../components/projects/projectSnippets";
import {
  assetName,
  formatAllocation,
  formatDateTime,
  groupAssets,
  membershipLabel,
} from "../../components/projects/projectFormat";
import { spendVsAllocation } from "./MyProjects";
import {
  errorText,
  getAgentSetup,
  getMyProject,
  getMyProjectUsage,
  getProjectKey,
  getUsageTrend,
  leaveProject,
  rotateProjectKey,
  withoutSecret,
} from "../../services/projectsPortalService";

ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, ChartTooltip);

const isoDate = (d) => d.toISOString().slice(0, 10);

const Section = ({ title, children, testId }) => (
  <Card variant="outlined" sx={{ mb: 3 }} data-testid={testId}>
    <CardContent>
      <Typography variant="h6" gutterBottom>
        {title}
      </Typography>
      {children}
    </CardContent>
  </Card>
);

const QuickStart = ({ assets }) => {
  const [tab, setTab] = useState(0);
  const llms = llmSlugs(assets);
  const base = gatewayBaseUrl();
  if (llms.length === 0) {
    return (
      <Typography variant="body2" color="text.secondary">
        This project has no model providers yet.
      </Typography>
    );
  }
  const first = llms[0].slug;
  const snippets = [
    { label: "OpenAI SDK", value: openAISnippet(base, first) },
    { label: "Anthropic SDK", value: anthropicSnippet(base, first) },
    { label: "curl", value: curlSnippet(base, first) },
  ];
  return (
    <>
      <Typography variant="body2" sx={{ mb: 1 }}>
        Set <code>{KEY_ENV}</code> to your project key. Every request made with it is charged to this project.
      </Typography>
      <Typography variant="subtitle2" sx={{ mt: 2 }}>
        Model providers
      </Typography>
      {llms.map((l) => (
        <Box key={l.id} sx={{ mb: 1 }}>
          <Typography variant="body2" color="text.secondary">
            {l.name} (<code>{l.slug}</code>)
          </Typography>
          <CopyableCode value={openAIBaseUrl(base, l.slug)} label={`${l.name} base URL`} />
        </Box>
      ))}
      <Tabs value={tab} onChange={(_, v) => setTab(v)} sx={{ mt: 2 }}>
        {snippets.map((s) => (
          <Tab key={s.label} label={s.label} />
        ))}
      </Tabs>
      <Box sx={{ mt: 1 }}>
        <CopyableBlock value={snippets[tab].value} label={`${snippets[tab].label} example`} testId="quick-start-snippet" />
      </Box>
      {tab === 1 && (
        <Typography variant="caption" color="text.secondary">
          The Anthropic SDK example is for an Anthropic model provider.
        </Typography>
      )}
    </>
  );
};

const MyUsage = ({ usage, trend }) => {
  const u = usage?.usage;
  return (
    <>
      <Box sx={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
        <Box>
          <Typography variant="caption" color="text.secondary">
            My spend this period
          </Typography>
          <Typography variant="h6" data-testid="my-spend">
            {spendVsAllocation(usage)}
          </Typography>
        </Box>
        <Box>
          <Typography variant="caption" color="text.secondary">
            Requests (30 days)
          </Typography>
          <Typography variant="h6">{u ? u.requests_30d : "—"}</Typography>
        </Box>
      </Box>
      {u && typeof u.percentage === "number" && (
        <Box sx={{ mt: 1 }}>
          <LinearProgress variant="determinate" value={Math.min(100, u.percentage)} />
          <Typography variant="caption" color="text.secondary">
            {u.percentage.toFixed(0)}% of your allocation ({formatAllocation(u.monthly_budget, u.currency)})
          </Typography>
        </Box>
      )}
      {usage && (typeof usage.ceiling_percentage === "number" || usage.ceiling_mixed_currency) && (
        <Box sx={{ mt: 2 }} data-testid="project-ceiling">
          <Typography variant="caption" color="text.secondary">
            Project budget used
          </Typography>
          {usage.ceiling_mixed_currency ? (
            <Typography variant="body2">The project&apos;s spend this period is in more than one currency.</Typography>
          ) : (
            <>
              <LinearProgress
                variant="determinate"
                color={usage.ceiling_percentage >= 100 ? "error" : "primary"}
                value={Math.min(100, usage.ceiling_percentage)}
              />
              <Typography variant="body2">{usage.ceiling_percentage.toFixed(0)}%</Typography>
            </>
          )}
        </Box>
      )}
      {trend?.labels?.length > 0 && (
        <Box sx={{ mt: 2, height: 160 }}>
          <Line
            options={{ responsive: true, maintainAspectRatio: false, plugins: { legend: { display: false } } }}
            data={{
              labels: trend.labels,
              datasets: [{ label: "My spend", data: trend.datasets?.[1]?.data || [], tension: 0.1 }],
            }}
          />
        </Box>
      )}
    </>
  );
};

/**
 * One of the user's projects: their key, how to use it, what the project
 * gives, their own usage, and Leave. It never shows another member's spend.
 */
const ProjectPage = () => {
  const { id } = useParams();
  const navigate = useNavigate();
  const [mp, setMp] = useState(null);
  const [key, setKey] = useState(null);
  const [usage, setUsage] = useState(null);
  const [trend, setTrend] = useState(null);
  const [loading, setLoading] = useState(true);
  const [notFound, setNotFound] = useState(false);
  const [error, setError] = useState(null);
  const [confirmLeave, setConfirmLeave] = useState(false);

  const load = useCallback(async () => {
    try {
      const project = await getMyProject(id);
      setMp(project);
      const [k, u] = await Promise.allSettled([getProjectKey(id), getMyProjectUsage(id)]);
      // The key's state only; the secret is fetched again on demand.
      setKey(k.status === "fulfilled" ? withoutSecret(k.value) : null);
      const usageValue = u.status === "fulfilled" ? u.value : null;
      setUsage(usageValue);
      if (project?.app_id) {
        const end = new Date();
        const start = new Date(end.getTime() - 30 * 24 * 3600 * 1000);
        try {
          setTrend(await getUsageTrend(project.app_id, isoDate(start), isoDate(end)));
        } catch {
          setTrend(null);
        }
      }
    } catch (e) {
      if (e?.response?.status === 404) setNotFound(true);
      else setError(errorText(e, "Could not load the project"));
    } finally {
      setLoading(false);
    }
  }, [id]);

  useEffect(() => {
    load();
  }, [load]);

  const loadAgentSetup = useCallback((providerId) => getAgentSetup(id, providerId), [id]);

  const leave = async () => {
    setConfirmLeave(false);
    try {
      await leaveProject(id);
      navigate("/portal/projects");
    } catch (e) {
      setError(errorText(e, "Could not leave the project"));
    }
  };

  if (loading) {
    return (
      <Box sx={{ display: "flex", justifyContent: "center", mt: 6 }}>
        <CircularProgress />
      </Box>
    );
  }
  if (notFound || !mp) {
    return (
      <Container maxWidth="lg" sx={{ py: 3 }}>
        <Alert severity="info">{error || "You are not a member of this project."}</Alert>
        <Button sx={{ mt: 2 }} onClick={() => navigate("/portal/projects")}>
          Back to projects
        </Button>
      </Container>
    );
  }

  const attrs = mp.project.attributes;
  const status = membershipLabel(mp);
  const archived = status === "Archived";
  const suspended = status === "Suspended";

  return (
    <Container maxWidth="lg" sx={{ py: 3 }}>
      <Button size="small" onClick={() => navigate("/portal/projects")} sx={{ mb: 1 }}>
        All projects
      </Button>
      <Box sx={{ display: "flex", alignItems: "center", gap: 2, flexWrap: "wrap" }}>
        <Typography variant="h4">{attrs.name}</Typography>
        <Chip label={status} color={status === "Active" ? "success" : "default"} size="small" />
      </Box>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
        Budget code {attrs.budget_code}
        {attrs.description ? ` · ${attrs.description}` : ""}
      </Typography>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }} onClose={() => setError(null)}>
          {error}
        </Alert>
      )}
      {archived && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          This project is archived. Requests made with your key are refused.
        </Alert>
      )}
      {suspended && !archived && (
        <Alert severity="warning" sx={{ mb: 2 }}>
          Your membership is suspended. Requests made with your key are refused until a project lead or
          coordinator reactivates you.
        </Alert>
      )}

      <Section title="Your key" testId="project-key">
        {key ? (
          <>
            <KeyField
              keyId={key.key_id}
              label="project key"
              loadSecret={async () => (await getProjectKey(id))?.secret}
              onRotate={async () => {
                const rotated = await rotateProjectKey(id);
                setKey(withoutSecret(rotated));
                return rotated;
              }}
              rotateDisabled={suspended || archived}
              onError={setError}
            />
            <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
              Last used: {formatDateTime(usage?.usage?.last_access_at)}
            </Typography>
          </>
        ) : (
          <Typography variant="body2" color="text.secondary">
            Your key is not available.
          </Typography>
        )}
      </Section>

      <Section title="Quick start" testId="quick-start">
        <QuickStart assets={mp.assets} />
      </Section>

      {!suspended && !archived && (
        <Section title="Set up a coding agent" testId="agent-setup">
          <AgentSetup load={loadAgentSetup} keyName="your project key" />
        </Section>
      )}

      <Section title="What you can use" testId="project-assets">
        {groupAssets(mp.assets).length === 0 && (
          <Typography variant="body2" color="text.secondary">
            Nothing yet.
          </Typography>
        )}
        {groupAssets(mp.assets).map((g) => (
          <Box key={g.type} sx={{ mb: 1.5 }}>
            <Typography variant="subtitle2">{g.label}</Typography>
            <Box sx={{ display: "flex", gap: 1, flexWrap: "wrap", mt: 0.5 }}>
              {g.items.map((a) => (
                <Chip key={`${a.type}-${a.id}`} size="small" label={assetName(a)} />
              ))}
            </Box>
          </Box>
        ))}
      </Section>

      <Section title="My usage" testId="my-usage">
        <MyUsage usage={usage} trend={trend} />
      </Section>

      <Box sx={{ mt: 2 }}>
        <Button color="error" variant="outlined" onClick={() => setConfirmLeave(true)}>
          Leave project
        </Button>
      </Box>
      <Dialog open={confirmLeave} onClose={() => setConfirmLeave(false)}>
        <DialogTitle>Leave {attrs.name}?</DialogTitle>
        <DialogContent>
          <DialogContentText>
            Your key for this project stops working at once. Your usage history stays. To come back you need a
            new invite.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setConfirmLeave(false)}>Cancel</Button>
          <Button color="error" onClick={leave}>
            Leave
          </Button>
        </DialogActions>
      </Dialog>
    </Container>
  );
};

export default ProjectPage;
