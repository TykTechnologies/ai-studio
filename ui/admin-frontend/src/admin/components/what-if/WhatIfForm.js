import React, { useEffect, useState } from "react";
import {
  Alert,
  Autocomplete,
  Box,
  Checkbox,
  FormControlLabel,
  MenuItem,
  Radio,
  RadioGroup,
  Stack,
  Switch,
  TextField,
  Typography,
} from "@mui/material";
import DateRangePicker from "../common/DateRangePicker";
import useAgentTypeCatalog from "../coding-agents/useAgentTypeCatalog";
import { agentTypeName, apiError, daysAgo, formatTime } from "../coding-agents/format";
import { codingSessionService } from "../../services/codingSessionService";
import { whatIfService } from "../../services/whatIfService";
import { PrimaryButton } from "../../styles/sharedStyles";
import apiClient from "../../utils/apiClient";
import { listAll } from "../../utils/listAll";
import { P } from "../../rbac/permissions";
import { usePermissions } from "../../context/PermissionsContext";
import { LEVERS, readsContent } from "./levers";

const MAX_SESSIONS = 20;

const initialParams = Object.fromEntries(
  LEVERS.map((l) => [l.id, Object.fromEntries(l.fields.map((f) => [f.name, f.initial]))]),
);

const keptFor = (days) => (days ? `${days} ${days === 1 ? "day" : "days"}` : "some days");

/** The rows of the model prices that have a price: { vendor, model }. */
const pricedModels = (rows) =>
  rows
    .map(({ attributes: a = {} }) => ({ vendor: a.vendor, model: a.model_name, priced: a.cpt > 0 || a.cpit > 0 }))
    .filter((m) => m.priced && m.vendor && m.model)
    .sort((a, b) => a.model.localeCompare(b.model) || a.vendor.localeCompare(b.vendor));

/** The parameters of model_routing, chosen from the models that have a price. */
const RoutingFields = ({ models, params, onChange }) => (
  <>
    <Autocomplete
      freeSolo
      size="small"
      sx={{ minWidth: 300 }}
      options={[...new Set(models.map((m) => m.model))]}
      inputValue={params.from}
      onInputChange={(_, from) => onChange({ from })}
      renderInput={(props) => <TextField {...props} label="Instead of the model" />}
    />
    <Autocomplete
      size="small"
      sx={{ minWidth: 300 }}
      options={models}
      value={models.find((m) => m.vendor === params.to_vendor && m.model === params.to_model) || null}
      onChange={(_, m) => onChange({ to_vendor: m?.vendor || "", to_model: m?.model || "" })}
      getOptionLabel={(m) => `${m.model} (${m.vendor})`}
      getOptionKey={(m) => `${m.vendor}/${m.model}`}
      renderInput={(props) => <TextField {...props} label="Use" helperText="Models with a price" />}
    />
  </>
);

const sessionText = (s, catalog) =>
  s.started_at
    ? [agentTypeName(s.agent_type, catalog), s.user_name || "unknown user", formatTime(s.started_at)].join(", ")
    : `Session ${s.id}`;

/**
 * Asks for a run. sessionIds are chosen from the start; onCreated gets the run.
 * retentionDays is how long the details of calls are kept, once it is known.
 */
const WhatIfForm = ({ sessionIds, retentionDays, onCreated }) => {
  const { can, canAnywhere } = usePermissions();
  const readsProjects = canAnywhere(P.PROJECTS_READ);
  const readsPrices = canAnywhere(P.MODEL_PRICES_READ);
  const catalog = useAgentTypeCatalog();
  const [name, setName] = useState("");
  const [shared, setShared] = useState(false);
  const [by, setBy] = useState(sessionIds.length > 0 ? "sessions" : "period");
  const [chosen, setChosen] = useState(sessionIds.map((id) => ({ id })));
  const [recent, setRecent] = useState([]);
  const [period, setPeriod] = useState({ start: daysAgo(29), end: daysAgo(0) });
  const [agentType, setAgentType] = useState("");
  const [project, setProject] = useState("");
  const [projects, setProjects] = useState([]);
  const [models, setModels] = useState([]);
  const [levers, setLevers] = useState(["unused_mcp_tools"]);
  const [params, setParams] = useState(initialParams);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    let current = true;
    codingSessionService
      .list({ start_date: daysAgo(30), end_date: daysAgo(0), page: 1, page_size: 100 })
      .then(({ data }) => {
        if (!current) return;
        setRecent(data);
        setChosen((old) => old.map((s) => data.find((r) => r.id === s.id) || s));
      })
      .catch((err) => current && setError(apiError(err, "Could not load the sessions.")));
    if (readsProjects) {
      listAll(apiClient, "/projects")
        .then((res) => current && setProjects((res.data?.data || []).map((p) => ({ id: String(p.id), name: p.attributes?.name }))))
        .catch(() => {}); // the period can do without
    }
    return () => {
      current = false;
    };
  }, [readsProjects]);

  useEffect(() => {
    if (!readsPrices) return undefined;
    let current = true;
    listAll(apiClient, "/model-prices")
      .then((res) => current && setModels(pricedModels(res.data?.data || [])))
      .catch(() => {}); // the names can be typed
    return () => {
      current = false;
    };
  }, [readsPrices]);

  const change = (id, values) => setParams((old) => ({ ...old, [id]: { ...old[id], ...values } }));
  const applies = (l) => !l.unavailable && !(by === "period" ? l.sessionsOnly : l.periodOnly);
  const active = LEVERS.filter((l) => applies(l) && levers.includes(l.id));
  const filled = active.every((l) => l.fields.every((f) => String(params[l.id][f.name]).trim() !== ""));
  const needsContent = active.some((l) => l.id === "tool_rule") && readsContent(params.tool_rule.rule);
  const refused = needsContent && !can(P.TRACE_CONTENT_READ);
  const complete = !refused && name.trim() !== "" && active.length > 0 && filled && (by === "period" || chosen.length > 0);

  const save = async () => {
    setSaving(true);
    setError("");
    const scope =
      by === "sessions"
        ? { session_ids: chosen.map((s) => s.id) }
        : {
            start_date: period.start,
            end_date: period.end,
            ...(agentType && { agent_type_id: agentType }),
            ...(project && { project_id: Number(project) }),
          };
    try {
      const run = await whatIfService.create({
        name: name.trim(),
        shared,
        ...scope,
        levers: active.map((l) => ({
          id: l.id,
          params: Object.fromEntries(
            l.fields.map((f) => [f.name, f.number ? Number(params[l.id][f.name]) : params[l.id][f.name].trim()]),
          ),
        })),
      });
      onCreated(run);
    } catch (err) {
      setError(apiError(err, "Could not start the calculation."));
      setSaving(false);
    }
  };

  return (
    <Stack spacing={2}>
      {error && <Alert severity="error">{error}</Alert>}
      <TextField size="small" id="what-if-name" label="Name" value={name} onChange={(e) => setName(e.target.value)} sx={{ maxWidth: 480 }} />
      <RadioGroup row aria-label="Calls" value={by} onChange={(e) => setBy(e.target.value)}>
        <FormControlLabel value="period" control={<Radio />} label="All calls of a period" />
        <FormControlLabel value="sessions" control={<Radio />} label="Single sessions" />
      </RadioGroup>
      {by === "sessions" ? (
        <Autocomplete
          multiple
          options={recent}
          value={chosen}
          onChange={(_, v) => setChosen(v.slice(0, MAX_SESSIONS))}
          getOptionLabel={(s) => sessionText(s, catalog)}
          getOptionKey={(s) => s.id}
          isOptionEqualToValue={(a, b) => a.id === b.id}
          renderInput={(props) => (
            <TextField
              {...props}
              size="small"
              label="Sessions"
              helperText={`At most ${MAX_SESSIONS} of the last 100 sessions of 30 days. The details of calls are kept for ${keptFor(retentionDays)} only; sessions without them are left out where they are needed.`}
            />
          )}
        />
      ) : (
        <Stack direction="row" spacing={2} useFlexGap sx={{ flexWrap: "wrap", alignItems: "center" }}>
          <DateRangePicker
            startDate={period.start}
            endDate={period.end}
            onStartDateChange={(start) => setPeriod((p) => ({ ...p, start }))}
            onEndDateChange={(end) => setPeriod((p) => ({ ...p, end }))}
          />
          <TextField select size="small" id="what-if-agent-type" label="Agent type" value={agentType} onChange={(e) => setAgentType(e.target.value)} sx={{ minWidth: 180 }}>
            <MenuItem value="">All</MenuItem>
            {catalog.map((t) => (
              <MenuItem key={t.id} value={t.id}>
                {t.name}
              </MenuItem>
            ))}
          </TextField>
          {projects.length > 0 && (
            <TextField select size="small" id="what-if-project" label="Project" value={project} onChange={(e) => setProject(e.target.value)} sx={{ minWidth: 180 }}>
              <MenuItem value="">All</MenuItem>
              <MenuItem value="0">No project</MenuItem>
              {projects.map((p) => (
                <MenuItem key={p.id} value={p.id}>
                  {p.name}
                </MenuItem>
              ))}
            </TextField>
          )}
        </Stack>
      )}
      <Box role="group" aria-label="Changes">
        {LEVERS.map((l) => {
          const usable = applies(l);
          const on = usable && levers.includes(l.id);
          const note = !l.unavailable && !usable && (l.sessionsOnly
              ? ` Only for single sessions: it needs the details of single calls, which are kept for ${keptFor(retentionDays)} only.`
              : " Only for a period.");
          const kept = l.details && ` The details of a call can be looked at for ${keptFor(retentionDays)} only.`;
          return (
            <Box key={l.id} sx={{ mb: 1 }}>
              <FormControlLabel
                disabled={!usable}
                control={
                  <Checkbox
                    checked={on}
                    onChange={(e) => setLevers((old) => (e.target.checked ? [...old, l.id] : old.filter((id) => id !== l.id)))}
                  />
                }
                label={l.name}
              />
              <Typography variant="body2" color="text.secondary" sx={{ ml: 4 }}>
                {l.help}
                {note}
                {kept}
              </Typography>
              {on && l.fields.length > 0 && (
                <Stack direction="row" spacing={2} useFlexGap sx={{ ml: 4, mt: 1, flexWrap: "wrap" }}>
                  {models.length > 0 && l.fields.some((f) => f.priced) && (
                    <RoutingFields models={models} params={params[l.id]} onChange={(values) => change(l.id, values)} />
                  )}
                  {l.fields.filter((f) => !f.priced || models.length === 0).map((f) => (
                    <TextField
                      key={f.name}
                      size="small"
                      id={`what-if-${l.id}-${f.name}`}
                      label={f.label}
                      helperText={f.hint}
                      select={Boolean(f.options)}
                      type={f.number && !f.options ? "number" : undefined}
                      value={params[l.id][f.name]}
                      onChange={(e) => change(l.id, { [f.name]: e.target.value })}
                      sx={{ minWidth: 160 }}
                    >
                      {f.options &&
                        Object.entries(f.options).map(([value, label]) => (
                          <MenuItem key={value} value={value}>
                            {label}
                          </MenuItem>
                        ))}
                    </TextField>
                  ))}
                </Stack>
              )}
              {on && l.id === "tool_rule" && needsContent && (
                <Alert severity={refused ? "error" : "info"} sx={{ ml: 4, mt: 1 }}>
                  {refused
                    ? "Rules about commands and files need the captured content of the calls, which you may not read."
                    : "The rule is checked with the captured content of the calls. The audit log says for which sessions you read it."}
                </Alert>
              )}
            </Box>
          );
        })}
      </Box>
      <FormControlLabel
        control={<Switch checked={shared} onChange={(e) => setShared(e.target.checked)} />}
        label="Share with everybody who can see the analytics"
      />
      <Box>
        <PrimaryButton onClick={save} disabled={saving || !complete}>
          Calculate
        </PrimaryButton>
      </Box>
    </Stack>
  );
};

export default WhatIfForm;
