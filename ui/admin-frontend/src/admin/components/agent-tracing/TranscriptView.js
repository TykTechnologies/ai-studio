import React, { useEffect, useMemo, useRef, useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { observeElementRect, useVirtualizer } from "@tanstack/react-virtual";
import { Alert, Box, Button, Chip, Collapse, Divider, Link, Stack, Tooltip, Typography } from "@mui/material";
import CheckCircleIcon from "@mui/icons-material/CheckCircle";
import ErrorIcon from "@mui/icons-material/Error";
import HourglassEmptyIcon from "@mui/icons-material/HourglassEmpty";
import Unverified from "../common/Unverified";
import { useSessionDetail } from "./SessionDetailContext";
import {
  agentRollup,
  argPreview,
  buildSubAgentRows,
  buildTranscript,
  confidenceStyle,
  gatewayChip,
  partOf,
  partText,
  resultPreview,
  rowIndexOf,
  stepLatency,
} from "./transcriptModel";
import { attrNames, attributionOf, attrsOf, catalogueMatchText, formatBytes, ms, partPlaceholder, resourceName, spanTimes, withheldText } from "./spanModel";
import { formatCost, formatDuration, formatTokens } from "./sessionFilters";
import { RedactedText } from "./SpanDrawer";
import CapturedMarkdown from "./CapturedMarkdown";
import { DecisionList } from "./ToolDecisions";
import ComplianceEventLink from "./ComplianceEventLink";

// The Transcript ("Trajectory") view, the default (spec §6.2 View 1): the
// session read like a conversation, turn by turn. Rows are virtualised with
// variable heights, so the DOM stays bounded however many spans there are.

const USER_LINES = 6;
const ROW_ESTIMATE = 96;

// Session content modes that keep no content: the transcript says so once,
// at the top (ContentModeNotice), instead of on every row.
const NO_CONTENT_MODES = new Set(["off", "metadata", "hashed"]);
const NOT_CAPTURED_STATES = new Set(["off", "not_captured", "metadata", "hashed"]);
const CAPTURED_STATES = new Set(["full", "redacted", "truncated"]);

const Placeholder = ({ span, part, fallback }) => {
  const { detail } = useSessionDetail();
  const withheld = withheldText(span);
  if (withheld) {
    return (
      <Typography variant="caption" color="text.secondary" display="block" data-testid="content-withheld">
        {withheld}
      </Typography>
    );
  }
  const p = partOf(span, part);
  const quiet = NO_CONTENT_MODES.has(detail?.session?.content_mode);
  let text = p ? partPlaceholder(p).text : null;
  if (quiet && (!p || NOT_CAPTURED_STATES.has(p.content_state || "not_captured"))) {
    text = p?.content_state === "metadata" && p.original_bytes ? `${formatBytes(p.original_bytes)}, not captured` : fallback;
  }
  if (!text) return null;
  return (
    <Typography variant="caption" color="text.secondary" display="block" data-testid="content-placeholder">
      {text}
    </Typography>
  );
};

const SelectableBox = ({ span, children, sx, ...rest }) => {
  const { selectedId, dispatch } = useSessionDetail();
  const selected = span && span.span_id === selectedId;
  return (
    <Box
      data-span-id={span?.span_id}
      aria-current={selected ? "true" : undefined}
      onClick={(e) => {
        e.stopPropagation();
        if (span) dispatch({ type: "open", id: span.span_id });
      }}
      sx={{
        cursor: span ? "pointer" : "default",
        borderRadius: 1,
        outline: selected ? 2 : 0,
        outlineStyle: "solid",
        outlineColor: "primary.main",
        ...sx,
      }}
      {...rest}
    >
      {children}
    </Box>
  );
};

const EventChip = ({ span }) => {
  const { text, severity } = gatewayChip(span);
  return (
    <SelectableBox span={span} component="span" sx={{ display: "inline-block", mr: 0.5, mb: 0.5 }}>
      <Chip size="small" label={text} color={severity} variant={severity === "default" ? "outlined" : "filled"} data-testid="gateway-chip" />
      {/* tkg.2: the guardrail's compliance events on Filter Events. */}
      <Box component="span" sx={{ ml: 0.5 }}>
        <ComplianceEventLink span={span} />
      </Box>
    </SelectableBox>
  );
};

const TurnDivider = ({ row }) => {
  const decisions = useSessionDetail().decisions.byTurn.get(row.traceId);
  return (
    <Box sx={{ pt: 2, pb: 1 }}>
      <Stack direction="row" alignItems="center" spacing={1} data-testid="turn-divider">
        <Divider sx={{ flexGrow: 1 }} />
        <Typography variant="caption" color="text.secondary">
          Turn {row.index} · {formatDuration(row.durationMs)} · {formatCost(row.costMicros)}
        </Typography>
        <Divider sx={{ flexGrow: 1 }} />
      </Stack>
      {decisions && <DecisionList decisions={decisions} label="Tool rule decisions in this turn" />}
    </Box>
  );
};

const UserMessage = ({ span }) => {
  const [open, setOpen] = useState(false);
  const text = partText(span, "user_message");
  const lines = text ? text.split("\n").length : 0;
  const long = text && (lines > USER_LINES || text.length > USER_LINES * 120);
  return (
    <SelectableBox span={span} sx={{ p: 1.5, mb: 1, bgcolor: "action.hover" }} data-testid="user-message">
      <Typography variant="caption" color="text.secondary">
        User
      </Typography>
      {text ? (
        <>
          <Box
            sx={
              long && !open
                ? { display: "-webkit-box", WebkitLineClamp: USER_LINES, WebkitBoxOrient: "vertical", overflow: "hidden" }
                : undefined
            }
          >
            <Typography variant="body2" component="div">
              <RedactedText text={text} />
            </Typography>
          </Box>
          {long && (
            <Link component="button" variant="caption" onClick={(e) => {
                e.stopPropagation();
                setOpen((o) => !o);
              }}>
              {open ? "Show less" : "Show more"}
            </Link>
          )}
        </>
      ) : (
        <Placeholder span={span} part={partOf(span, "user_message") ? "user_message" : "request"} fallback="Not captured" />
      )}
    </SelectableBox>
  );
};

const StatusIcon = ({ span }) => {
  if (span.status === "error") return <ErrorIcon fontSize="small" color="error" titleAccess="Error" />;
  if (!span.end_time || span.status === "in_progress") return <HourglassEmptyIcon fontSize="small" color="disabled" titleAccess="No result observed" />;
  return <CheckCircleIcon fontSize="small" color="success" titleAccess="OK" />;
};

const NextConnector = ({ tool, next }) => {
  const { dispatch } = useSessionDetail();
  if (!next) return null;
  const gap = ms(next.start_time) - spanTimes(tool).end;
  const model = next.response_model || next.request_model || next.name;
  return (
    <Typography variant="caption" color="text.secondary" display="block" sx={{ pl: 2, py: 0.5 }} data-testid="next-connector">
      →{" "}
      <Link
        component="button"
        variant="caption"
        onClick={(e) => {
          e.stopPropagation();
          dispatch({ type: "open", id: next.span_id });
        }}
      >
        next: {next.kind === "llm_inference" ? "LLM call" : next.name} <code>{model}</code>
      </Link>{" "}
      ({gap >= 0 ? `${formatDuration(gap)} later` : "overlapping"}) used this result
    </Typography>
  );
};

// Where Studio ran the tool (span.attribution.via, jyx.51); client-side
// calls have their own badge, unknown values none.
const VIA_LABELS = { studio_mcp: "via Studio MCP", studio_rest: "via Studio REST tool" };

const ToolCard = ({ item }) => {
  const { resources, index, decisions } = useSessionDetail();
  const { span, events, next } = item;
  const decided = decisions.byStep.get(span.span_id);
  const attr = attributionOf(span);
  // The model called a tool its request did not offer (the requesting LLM
  // span lists such calls): a governance signal.
  const requester = span.parent_span_id ? index?.byId?.get(span.parent_span_id)?.span : null;
  const notOffered = Boolean(requester && span.tool_name && attrNames(attrsOf(requester)["tyk.tool_calls.not_offered"]).includes(span.tool_name));
  const match = catalogueMatchText(span);
  const weakMatch = attrsOf(span)["tyk.attribution.confidence"] === "weak";
  const style = confidenceStyle(span.parent_confidence);
  const args = partText(span, "tool_args");
  const result = partText(span, "tool_result");
  const resultPart = partOf(span, "tool_result");
  const clientSide = span.kind === "inferred_client_tool" || attr.via === "client";
  const catalogueName =
    attr.catalogue_type && attr.catalogue_id
      ? resourceName(resources, { resource_type: attr.catalogue_type, resource_id: attr.catalogue_id })
      : "";
  // "No result observed" means the call was abandoned (the turn closed
  // without its result) or is still open. A client-side tool's result is
  // never stored on its span (it lives in the next request), so a missing
  // tool_result part says nothing about whether the result came back.
  const noResult = !span.end_time || span.error_type === "abandoned";
  return (
    <Box sx={{ mb: 0.5 }}>
      <SelectableBox
        span={span}
        data-testid="tool-card"
        sx={{
          p: 1,
          borderLeft: 3,
          borderLeftStyle: style.border,
          borderLeftColor: span.status === "error" ? "error.main" : "primary.light",
          bgcolor: "background.paper",
          border: 1,
          borderColor: "divider",
        }}
      >
        <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
          <StatusIcon span={span} />
          <Typography variant="body2" sx={{ fontFamily: "monospace" }}>
            {span.tool_name || span.name}({args != null ? argPreview(args) : ""})
          </Typography>
          {span.end_time && (
            <Typography variant="caption" color="text.secondary">
              {formatDuration(stepLatency(span))}
            </Typography>
          )}
          {(attr.server || attr.catalogue_type === "mcp_server") && (
            <Chip size="small" variant="outlined" label={`MCP · ${attr.server || catalogueName}`} data-testid="mcp-badge" />
          )}
          {(span.kind === "datasource_call" || attr.catalogue_type === "datasource") && (
            <Chip size="small" variant="outlined" label={`datasource · ${catalogueName || resourceName(resources, span) || span.name}`} />
          )}
          {notOffered && (
            <Tooltip title="The request did not offer this tool to the model">
              <Chip size="small" color="warning" variant="outlined" label="not offered" sx={{ color: "text.primary" }} data-testid="not-offered-badge" />
            </Tooltip>
          )}
          {weakMatch && (
            <Tooltip title={match}>
              <Chip size="small" variant="outlined" label="weak catalogue match" data-testid="weak-match-badge" />
            </Tooltip>
          )}
          {attr.via === "tyk_gateway" && <Chip size="small" variant="outlined" label="via Tyk Gateway" data-testid="via-gateway-badge" />}
          {VIA_LABELS[attr.via] && <Chip size="small" variant="outlined" label={VIA_LABELS[attr.via]} data-testid="via-studio-badge" />}
          {attr.in_catalogue === false && (
            <Tooltip title="The model called a tool that is not in this App's catalogue">
              <Chip size="small" color="warning" variant="outlined" label="not in App catalogue" sx={{ color: "text.primary" }} data-testid="not-in-catalogue-badge" />
            </Tooltip>
          )}
          {clientSide && <Chip size="small" variant="outlined" label="client-side (inferred)" data-testid="client-side-badge" />}
          {noResult && <Chip size="small" variant="outlined" label="no result observed" />}
          {style.badge && (
            <Tooltip title={`Linked by rule ${span.parent_rule || "?"} (${span.parent_confidence} confidence)${match ? `. ${match}` : ""}`}>
              <Chip size="small" color="warning" variant="outlined" label={style.badge} sx={{ color: "text.primary" }} data-testid="inferred-badge" />
            </Tooltip>
          )}
        </Stack>
        {result != null ? (
          <Typography variant="caption" color="text.secondary" display="block" sx={{ mt: 0.5 }} data-testid="result-preview">
            {resultPreview(result, resultPart?.original_bytes)}
          </Typography>
        ) : (
          <Placeholder span={span} part="tool_result" />
        )}
        {events.length > 0 && <Box sx={{ mt: 0.5 }}>{events.map((e) => <EventChip key={e.span_id} span={e} />)}</Box>}
      </SelectableBox>
      {decided && <DecisionList decisions={decided} label="Tool rule decisions about this step" />}
      <NextConnector tool={span} next={next} />
    </Box>
  );
};

const ToolGroup = ({ group }) =>
  group.length > 1 ? (
    <Box sx={{ pl: 1, borderLeft: 2, borderColor: "divider", mb: 1 }} data-testid="parallel-group">
      <Typography variant="caption" color="text.secondary">
        {group.length} parallel calls
      </Typography>
      {group.map((item) => (
        <ToolCard key={item.span.span_id} item={item} />
      ))}
    </Box>
  ) : (
    <ToolCard item={group[0]} />
  );

const AssistantStep = ({ row }) => {
  const s = row.span;
  const text = partText(s, "response");
  const reasoning = partText(s, "reasoning");
  const [showReasoning, setShowReasoning] = useState(false);
  const u = s.usage || {};
  const toolsAvailable = attrsOf(s)["tyk.tools.available"];
  // jyx.51: the tools the request offered, and calls to tools it did not.
  const offered = attrNames(attrsOf(s)["tyk.tools.offered"]);
  const notOffered = attrNames(attrsOf(s)["tyk.tool_calls.not_offered"]);
  // tkg.3: a captured response with no text only called tools; its tool
  // cards follow, so it says so instead of showing a content placeholder.
  const calls = (s.tool_call_ids || []).length;
  const toolCallsOnly =
    text == null && calls > 0 && !withheldText(s) && CAPTURED_STATES.has(partOf(s, "response")?.content_state);
  return (
    <Box sx={{ mb: 1 }} data-testid="assistant-step">
      <SelectableBox span={s} sx={{ p: 1.5 }}>
        <Typography variant="caption" color="text.secondary">
          Assistant
        </Typography>
        {reasoning != null && (
          <Box>
            <Link component="button" variant="caption" onClick={(e) => {
                e.stopPropagation();
                setShowReasoning((o) => !o);
              }}>
              {showReasoning ? "Hide reasoning" : "Show reasoning"}
            </Link>
            <Collapse in={showReasoning}>
              <Typography variant="body2" color="text.secondary" sx={{ fontStyle: "italic" }}>
                <RedactedText text={reasoning} />
              </Typography>
            </Collapse>
          </Box>
        )}
        {text != null ? (
          <CapturedMarkdown content={text} />
        ) : toolCallsOnly ? (
          <Typography variant="caption" color="text.secondary" display="block" data-testid="tool-calls-only">
            Called {calls} tool{calls === 1 ? "" : "s"}
          </Typography>
        ) : (
          <Placeholder span={s} part="response" />
        )}
        <Stack direction="row" spacing={2} flexWrap="wrap" useFlexGap sx={{ mt: 0.5 }} data-testid="step-meta">
          <Typography variant="caption" color="text.secondary">
            {s.response_model || s.request_model || "model ?"}
          </Typography>
          <Typography variant="caption" color="text.secondary">
            {formatTokens(u.input_tokens)} in · {formatTokens(u.output_tokens)} out
          </Typography>
          {u.cost_micros ? (
            <Typography variant="caption" color="text.secondary">
              {formatCost(u.cost_micros)}
            </Typography>
          ) : null}
          {stepLatency(s) != null && (
            <Typography variant="caption" color="text.secondary">
              {formatDuration(stepLatency(s))}
            </Typography>
          )}
          {s.ttft_ms != null && (
            <Typography variant="caption" color="text.secondary">
              TTFT {s.ttft_ms} ms
            </Typography>
          )}
          {(s.finish_reasons || []).length > 0 && (
            <Typography variant="caption" color="text.secondary">
              {s.finish_reasons.join(", ")}
            </Typography>
          )}
          {s.status === "error" && (
            <Typography variant="caption" color="error">
              {s.error_type || "error"}
            </Typography>
          )}
          {toolsAvailable != null && (
            <Tooltip title={offered.length ? `Offered: ${offered.join(", ")}` : ""}>
              <Typography variant="caption" color="text.secondary" data-testid="tools-available">
                tools available: {toolsAvailable}
              </Typography>
            </Tooltip>
          )}
        </Stack>
        {notOffered.length > 0 && (
          <Tooltip title="The model called a tool this request did not offer it">
            <Chip
              size="small"
              color="warning"
              variant="outlined"
              sx={{ mt: 0.5, color: "text.primary" }}
              label={`called a tool not offered: ${notOffered.join(", ")}`}
              data-testid="not-offered-chip"
            />
          </Tooltip>
        )}
        {row.events.length > 0 && <Box sx={{ mt: 0.5 }}>{row.events.map((e) => <EventChip key={e.span_id} span={e} />)}</Box>}
      </SelectableBox>
      <Box sx={{ pl: 2 }}>
        {row.toolGroups.map((g) => (
          <ToolGroup key={g[0].span.span_id} group={g} />
        ))}
      </Box>
    </Box>
  );
};

const SubAgentCard = ({ row, depth }) => {
  const { detail, spans, expandAll } = useSessionDetail();
  const [open, setOpen] = useState(false);
  useEffect(() => setOpen(expandAll), [expandAll]);
  const r = agentRollup(row.agent, row.spans);
  const rows = useMemo(() => (open ? buildSubAgentRows(spans, detail, row.agent.id) : []), [open, spans, detail, row.agent.id]);
  return (
    <Box sx={{ mb: 1, ml: depth ? 2 : 0, border: 1, borderColor: "divider", borderRadius: 1 }} data-testid="subagent-card">
      <Button
        fullWidth
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        sx={{ justifyContent: "flex-start", textTransform: "none", p: 1 }}
      >
        <Stack sx={{ textAlign: "left", minWidth: 0 }}>
          <Typography variant="subtitle2" sx={{ overflowWrap: "anywhere" }}>
            {open ? "▾" : "▸"} Sub-agent: {row.agent.name}
            {row.agent.declared ? <> <Unverified verification="declared" /></> : " (inferred)"}
          </Typography>
          <Typography variant="caption" color="text.secondary">
            {r.llmCalls} LLM calls · {r.toolCalls} tool calls · {formatTokens(r.tokens)} tokens · {formatCost(r.costMicros)}
            {r.errors ? ` · ${r.errors} errors` : ""} · {formatDuration(r.durationMs)}
          </Typography>
        </Stack>
      </Button>
      <Collapse in={open} unmountOnExit>
        <Box sx={{ p: 1, pt: 0 }}>
          {rows.map((child) => (
            <RowContent key={child.key} row={child} depth={depth + 1} />
          ))}
        </Box>
      </Collapse>
    </Box>
  );
};

export const RowContent = ({ row, depth = 0 }) => {
  switch (row.type) {
    case "turn":
      return <TurnDivider row={row} />;
    case "user":
      return <UserMessage span={row.span} />;
    case "step":
      return <AssistantStep row={row} />;
    case "tool":
      return <ToolCard item={{ span: row.span, events: row.events || [], next: row.next }} />;
    case "event":
      return (
        <Box sx={{ mb: 1 }}>
          <EventChip span={row.span} />
        </Box>
      );
    case "subagent":
      return <SubAgentCard row={row} depth={depth} />;
    default:
      return null;
  }
};

const PreviewsNotice = () => {
  const { viewer, previews } = useSessionDetail();
  if (!viewer.can_read_content) {
    return (
      <Alert severity="info" sx={{ mb: 1 }}>
        Your role shows the structure of this session but not its content.
      </Alert>
    );
  }
  if (previews === "audit_unavailable") {
    return (
      <Alert severity="warning" sx={{ mb: 1 }}>
        Content previews are unavailable because the audit log could not be written. Open a step to load its content.
      </Alert>
    );
  }
  if (previews && previews !== "included") {
    return (
      <Alert severity="info" sx={{ mb: 1 }}>
        Content previews are not available. Open a step to load its content.
      </Alert>
    );
  }
  return null;
};

// Explains a session captured without content and how to capture it; the
// mode resolution is in docs/site/docs/agent-tracing.md ("Content modes").
const ContentModeNotice = () => {
  const { detail } = useSessionDetail();
  const session = detail?.session || {};
  const mode = session.content_mode;
  if (!NO_CONTENT_MODES.has(mode)) return null;
  return (
    <Alert severity="info" sx={{ mb: 1 }} data-testid="content-mode-notice">
      <Typography variant="body2" sx={{ mb: 0.5 }}>
        {mode === "off"
          ? "No content was captured for this session (content mode: off)."
          : `Only message sizes and structure were captured for this session (content mode: ${mode}).`}{" "}
        You can see each step's model, tool calls, timing, tokens and cost, but not the prompts, responses or tool
        payloads.
      </Typography>
      <Typography variant="body2">
        To capture content for new traffic, set <code>AGENT_TRACING_CONTENT_CEILING</code> to <code>redacted</code> or{" "}
        <code>full</code>, then raise the content mode in the{" "}
        {session.app_id ? (
          <Link component={RouterLink} to={`/admin/apps/${session.app_id}`}>
            App's Tracing settings
          </Link>
        ) : (
          "App's Tracing settings"
        )}{" "}
        or set <code>AGENT_TRACING_CONTENT_DEFAULT_MODE</code> for every App. Sessions already recorded keep what they
        captured.
      </Typography>
    </Alert>
  );
};

const TranscriptView = ({ height = 640 }) => {
  const { index, detail, selectedId } = useSessionDetail();
  const parent = useRef(null);
  const rows = useMemo(() => buildTranscript(index.ordered, detail), [index.ordered, detail]);
  const rowOf = useMemo(() => rowIndexOf(rows), [rows]);
  const virtualizer = useVirtualizer({
    count: rows.length,
    getScrollElement: () => parent.current,
    estimateSize: () => ROW_ESTIMATE,
    // A row that measures 0 (not laid out yet) keeps its estimate, so the
    // window never grows to every row.
    measureElement: (el) => el.getBoundingClientRect().height || ROW_ESTIMATE,
    overscan: 6,
    initialRect: { width: 960, height },
    // A container that reports no size yet (not laid out, or a test DOM)
    // still renders a viewport's worth of rows.
    observeElementRect: (instance, cb) =>
      observeElementRect(instance, (rect) => cb(rect.height ? rect : { width: rect.width || 960, height })),
  });

  useEffect(() => {
    const i = selectedId ? rowOf.get(selectedId) : undefined;
    if (i !== undefined) virtualizer.scrollToIndex(i, { align: "auto" });
  }, [selectedId, rowOf, virtualizer]);

  if (!rows.length) {
    return (
      <Typography variant="body2" color="text.secondary" sx={{ p: 2 }}>
        No spans in this range.
      </Typography>
    );
  }
  return (
    <>
      <ContentModeNotice />
      <PreviewsNotice />
      <Box
        ref={parent}
        role="feed"
        aria-label="Transcript"
        aria-busy="false"
        tabIndex={0}
        data-span-view="true"
        data-testid="transcript"
        sx={{ height, overflow: "auto", "&:focus-visible": { outline: 2, outlineStyle: "solid", outlineColor: "primary.main" } }}
      >
        <Box sx={{ height: virtualizer.getTotalSize(), position: "relative", width: "100%" }}>
          {virtualizer.getVirtualItems().map((v) => (
            <Box
              key={rows[v.index].key}
              data-index={v.index}
              ref={virtualizer.measureElement}
              role="article"
              data-testid="transcript-row"
              sx={{ position: "absolute", top: 0, left: 0, width: "100%", transform: `translateY(${v.start}px)`, px: 1 }}
            >
              <RowContent row={rows[v.index]} />
            </Box>
          ))}
        </Box>
      </Box>
    </>
  );
};

export default TranscriptView;
