import React, { useCallback, useEffect, useRef, useState } from "react";
import { Alert, CircularProgress, Table, TableBody, TableContainer, TableHead, TableRow, Typography } from "@mui/material";
import Section from "../components/common/Section";
import DatasetSection from "../components/retention/DatasetSection";
import PurgeStatus from "../components/retention/PurgeStatus";
import { NAMES, methodText, outcomeText, utcDate, utcTime } from "../components/retention/text";
import { apiErrorText } from "../components/token-auth/tokenAuthApi";
import { retentionService } from "../services/retentionService";
import {
  ContentBox,
  SecondaryOutlineButton,
  StyledPaper,
  StyledTableCell,
  StyledTableHeaderCell,
  StyledTableRow,
  TitleBox,
} from "../styles/sharedStyles";

// Settings > Data retention (TAS-108): how long chat records, proxy logs and
// compliance events are kept, and what the purge did. Full administrators
// (api/nav.go, routes.js).

const HISTORY = 20;

const seconds = (ms) => (ms === null ? "" : `${(ms / 1000).toLocaleString("en-US", { maximumFractionDigits: 1 })} s`);

const RetentionSettings = () => {
  const [settings, setSettings] = useState(null);
  const [runs, setRuns] = useState([]);
  const [error, setError] = useState("");
  const [runsError, setRunsError] = useState("");
  const [notice, setNotice] = useState(null); // { dataset, severity, text }
  const [rounds, setRounds] = useState({}); // by data set: a new one drops what was typed

  // Loads can overlap, and answer in any order: only the newest counts. Resolves to
  // whether the settings were read.
  const newest = useRef(0);
  const load = useCallback(async () => {
    newest.current += 1;
    const mine = newest.current;
    const current = () => mine === newest.current;
    const [ok] = await Promise.all([
      retentionService.settings().then(
        (s) => {
          if (current()) {
            setSettings(s);
            setError("");
          }
          return true;
        },
        (err) => {
          if (current()) setError(apiErrorText(err, "Failed to load the retention settings."));
          return false;
        },
      ),
      retentionService.runs(HISTORY).then(
        (r) => {
          if (current()) {
            setRuns(r);
            setRunsError("");
          }
        },
        (err) => {
          if (current()) setRunsError(apiErrorText(err, "Failed to load the last runs."));
        },
      ),
    ]);
    return ok;
  }, []);
  useEffect(() => {
    load();
  }, [load]);

  if (!settings) return error ? <Alert severity="error">{error}</Alert> : <CircularProgress />;

  const saved = (stored) => {
    // Also when loading fails now: the next change needs its updated_at.
    setSettings((s) => ({ ...s, datasets: s.datasets.map((d) => (d.dataset === stored.dataset ? stored : d)) }));
    setNotice({ dataset: stored.dataset, severity: "success", text: "Saved." });
    load();
  };
  // Says what came of a change that wasn't simply saved, with the stored period.
  const reload = async (dataset, severity, text) => {
    const ok = await load();
    setNotice({
      dataset,
      severity,
      text: `${text} ${ok ? "Below is the stored period." : "The stored period could not be loaded: what is below can be out of date."}`,
    });
    if (ok) setRounds((r) => ({ ...r, [dataset]: (r[dataset] || 0) + 1 }));
  };
  const conflict = (dataset) =>
    reload(dataset, "warning", "Nothing was saved: another administrator has changed this period in the meantime.");
  const unknown = (dataset, text) => reload(dataset, "error", text);

  return (
    <StyledPaper>
      <TitleBox>
        <Typography variant="headingXLarge">Data retention</Typography>
        <SecondaryOutlineButton onClick={load}>Refresh</SecondaryOutlineButton>
      </TitleBox>
      <ContentBox>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
          How long AI Studio keeps its records. Each kind has its own period, and everything is kept until you set one.
          Deleted records can&apos;t be restored.
        </Typography>
        {error && (
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
        )}
        <Section title="Status" sx={{ mb: 3 }} role="region" aria-label="Status">
          <PurgeStatus purge={settings.purge} datasets={settings.datasets} />
        </Section>
        {settings.datasets.map((d) => (
          <DatasetSection
            key={`${d.dataset}@${d.updated_at || ""}@${rounds[d.dataset] || 0}`}
            stored={d}
            purge={settings.purge}
            notice={notice?.dataset === d.dataset ? notice : null}
            onSaved={saved}
            onConflict={conflict}
            onUnknown={unknown}
          />
        ))}
        <Section
          title="Last runs"
          description="Checks that found nothing to delete are not listed."
          role="region"
          aria-label="Last runs"
        >
          {runsError && <Alert severity="error">{runsError}</Alert>}
          {!runsError && runs.length === 0 && <Typography variant="body2">Nothing was deleted yet.</Typography>}
          {runs.length > 0 && (
            <TableContainer>
              <Table size="small">
                <TableHead>
                  <TableRow>
                    {["Started", "Records", "What", "From before (UTC)", "Removed", "Took", "Result"].map((h) => (
                      <StyledTableHeaderCell key={h}>{h}</StyledTableHeaderCell>
                    ))}
                  </TableRow>
                </TableHead>
                <TableBody>
                  {runs.map((r) => (
                    <StyledTableRow key={r.id}>
                      <StyledTableCell>{utcTime(r.started_at)}</StyledTableCell>
                      <StyledTableCell>{NAMES[r.dataset]}</StyledTableCell>
                      <StyledTableCell>{methodText(r.method)}</StyledTableCell>
                      <StyledTableCell>{r.method === "late" ? "" : utcDate(r.cutoff)}</StyledTableCell>
                      <StyledTableCell>{r.rows_removed.toLocaleString("en-US")}</StyledTableCell>
                      <StyledTableCell>{seconds(r.duration_ms)}</StyledTableCell>
                      <StyledTableCell sx={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
                        {outcomeText(r.outcome)}
                        {r.error && `: ${r.error}`}
                      </StyledTableCell>
                    </StyledTableRow>
                  ))}
                </TableBody>
              </Table>
            </TableContainer>
          )}
        </Section>
      </ContentBox>
    </StyledPaper>
  );
};

export default RetentionSettings;
