import React, { useRef, useState } from "react";
import { Alert, Box, Button, Checkbox, Divider, FormControlLabel, IconButton, Stack, Switch, TextField, Typography } from "@mui/material";
import DeleteIcon from "@mui/icons-material/DeleteOutline";
import Section from "../common/Section";
import { useEdition } from "../../context/EditionContext";
import { MAX_REASON, NEW_RULE, canBlockUnchecked, changeRule, idProblem, ruleHints, uncheckedWarning } from "./toolRules";
import { SECTIONS, SERVER_KINDS, fits, lookup, sectionFits, serverKind, setIn, toLines, unknownKeys } from "./policyDocument";

const Choice = ({ options, value, onChange, ...props }) => (
  <TextField select size="small" value={value} onChange={(e) => onChange(e.target.value)} slotProps={{ select: { native: true }, inputLabel: { shrink: true } }} {...props}>
    {options.map(([id, name, disabled]) => (
      <option key={id} value={id} disabled={disabled}>
        {name}
      </option>
    ))}
  </TextField>
);

/** One entry per line. Blank lines stay while typing, but are no entries. */
const Lines = ({ value = [], onChange, ...props }) => {
  const [text, setText] = useState(value.join("\n"));
  const same = toLines(text).join("\n") === value.join("\n");
  return (
    <TextField
      multiline
      minRows={2}
      size="small"
      fullWidth
      value={same ? text : value.join("\n")}
      onChange={(e) => {
        setText(e.target.value);
        onChange(toLines(e.target.value));
      }}
      {...props}
    />
  );
};

/** tall: each row has several lines, so a line parts them. */
const Rows = ({ label, value = [], onChange, added, addLabel, tall, children }) => (
  <Box role="group" aria-label={label}>
    <Typography variant="body2" sx={{ mb: 1 }}>
      {label}
    </Typography>
    <Stack spacing={tall ? 3 : 2} divider={tall ? <Divider /> : undefined}>
      {value.map((row, i) => (
        // Rows have no identity of their own.
        // eslint-disable-next-line react/no-array-index-key
        <Box key={i} sx={{ display: "flex", gap: 1, alignItems: "flex-start" }}>
          <Box sx={{ display: "flex", flexWrap: "wrap", gap: 1, rowGap: tall ? 2 : 1, flex: 1, minWidth: 0 }}>
            {children(row, (next) => onChange(value.map((old, j) => (j === i ? next : old))), i)}
          </Box>
          <IconButton aria-label={`Remove ${label} ${i + 1}`} onClick={() => onChange(value.filter((_, j) => j !== i))}>
            <DeleteIcon />
          </IconButton>
        </Box>
      ))}
    </Stack>
    <Button size="small" onClick={() => onChange([...value, added])}>
      {addLabel}
    </Button>
  </Box>
);

const KIND_LABELS = { name: "Name", url: "URL", command: "Command" };

/** What an allowed server can have next to its name. */
const WITH_NAME = ["url", "command"];

/** Which MCP server is meant: its URL, its command, or its name. */
const ServerValue = ({ server, kinds, onChange }) => {
  const kind = serverKind(server, WITH_NAME) ?? "name";
  const { [kind]: value, ...rest } = server;
  return (
    <>
      <Choice
        label="By"
        options={kinds.map((k) => [k, KIND_LABELS[k]])}
        value={kind}
        onChange={(next) => onChange({ ...rest, [next]: next === "command" ? [] : "" })}
        sx={{ minWidth: 120 }}
      />
      {kind === "command" ? (
        <Lines
          label="Command"
          helperText="The program, then each argument on its own line."
          value={value}
          onChange={(lines) => onChange({ ...rest, command: lines })}
        />
      ) : (
        <TextField
          size="small"
          fullWidth
          label={KIND_LABELS[kind]}
          value={value}
          onChange={(e) => onChange({ ...rest, [kind]: e.target.value })}
        />
      )}
    </>
  );
};

const Select = ({ field, value, onChange }) => {
  const { isEnterprise } = useEdition();
  const options = field.options.map(([id, name]) =>
    !isEnterprise && field.enterprise?.includes(id) ? [id, `${name} (Enterprise)`, true] : [id, name],
  );
  // initial is what a missing value means.
  const shown = value ?? field.initial;
  return (
    <Choice
      label={field.label}
      helperText={field.help}
      options={shown === undefined ? [["", ""], ...options] : options}
      value={shown ?? ""}
      onChange={(next) => onChange(next === field.initial ? undefined : next)}
      fullWidth
    />
  );
};

/**
 * The rules. The decision log names a rule by its ID, so the ID of a rule in the
 * published version, base, is fixed.
 */
const ToolRules = ({ field, value = [], base, onChange }) => {
  // IDs that were given here to a rule while no other had them: they can be the
  // same as a published one that was removed, also halfway through typing.
  const given = useRef(new Set());
  const published = Array.isArray(base) ? base.map((r) => r?.id) : [];
  const isFixed = (i) => {
    const { id } = value[i];
    return published.includes(id) && !given.current.has(id) && value.findIndex((r) => r.id === id) === i;
  };
  const change = (i, patch) => {
    const next = changeRule(value, i, patch, isFixed(i));
    const { id } = next[i];
    if (id !== value[i].id && !value.some((r) => r.id === id)) given.current.add(id);
    onChange(next);
  };
  // Without a published rule, another one with its ID is not that rule.
  const changeRows = (next) => {
    value.forEach((r, i) => !next.includes(r) && isFixed(i) && given.current.add(r.id));
    onChange(next);
  };
  return (
    <Rows label={field.label} value={value} onChange={changeRows} added={NEW_RULE} addLabel="Add rule" tall>
      {(rule, _, i) => {
        const fixed = isFixed(i);
        const problem = idProblem(value, i);
        const tooLong = (rule.reason || "").length > MAX_REASON;
        return (
          <>
            <TextField
              size="small"
              fullWidth
              label="Rule"
              helperText="Such as shell:git push *--force*, read:**/.env, write:~/.ssh/** or mcp:jira/delete_*."
              value={rule.rule}
              onChange={(e) => change(i, { rule: e.target.value })}
            />
            {ruleHints(rule).map(({ text, suggested }) => (
              <Alert key={text} severity="info" sx={{ width: "100%", "& .MuiAlert-message": { minWidth: 0 } }}>
                {text}
                {/* On a line of its own that does not break: its spaces matter. */}
                {suggested && (
                  <Box component="code" sx={{ display: "block", whiteSpace: "pre", overflowX: "auto", mt: 0.5 }}>
                    {suggested}
                  </Box>
                )}
              </Alert>
            ))}
            <TextField
              size="small"
              label="ID"
              error={problem !== ""}
              helperText={problem || (fixed ? "Fixed, as it is published." : "Fixed once it is published.")}
              value={rule.id}
              disabled={fixed}
              onChange={(e) => change(i, { id: e.target.value })}
              sx={{ minWidth: 240 }}
            />
            <Choice label="Outcome" options={field.outcomes} value={rule.outcome} onChange={(outcome) => change(i, { outcome })} sx={{ minWidth: 180 }} />
            <Choice
              label="Mode"
              options={field.modes}
              value={rule.mode ?? "enforce"}
              onChange={(mode) => change(i, { mode })}
              helperText={rule.mode === "log_only" ? "Records what it would do, and does nothing." : undefined}
              sx={{ minWidth: 180 }}
            />
            <TextField
              size="small"
              fullWidth
              multiline
              label="Reason (optional)"
              error={tooLong}
              helperText={tooLong ? `At most ${MAX_REASON} characters.` : "What the agent and its user are told."}
              value={rule.reason ?? ""}
              onChange={(e) => change(i, { reason: e.target.value })}
            />
            {(canBlockUnchecked(rule) || rule.on_unavailable === "deny") && (
              <FormControlLabel
                control={
                  <Switch
                    checked={rule.on_unavailable === "deny"}
                    onChange={(e) => change(i, { on_unavailable: e.target.checked ? "deny" : undefined })}
                  />
                }
                label="Block when a check fails"
              />
            )}
            {rule.on_unavailable === "deny" && (
              <Alert severity="warning" sx={{ width: "100%" }}>
                {uncheckedWarning(rule)}
              </Alert>
            )}
          </>
        );
      }}
    </Rows>
  );
};

const INPUTS = {
  rules: ToolRules,
  text: ({ field, value = "", onChange }) => (
    <TextField
      size="small"
      fullWidth
      label={field.label}
      helperText={field.help}
      value={value}
      onChange={(e) => onChange(e.target.value || undefined)}
    />
  ),
  select: Select,
  switch: ({ field, value = false, onChange }) => (
    <FormControlLabel
      control={<Switch checked={value} onChange={(e) => onChange(e.target.checked)} />}
      label={field.label}
    />
  ),
  lines: ({ field, value, onChange }) => (
    <Lines label={field.label} helperText={field.help} value={value} onChange={onChange} />
  ),
  servers: ({ field, value, onChange }) => (
    <Rows label={field.label} value={value} onChange={onChange} added={{ name: "" }} addLabel="Add server">
      {(server, change) => (
        <>
          <ServerValue server={server} kinds={SERVER_KINDS} onChange={change} />
          {field.named && serverKind(server, WITH_NAME) && (
            <TextField
              size="small"
              label="Only with this name (optional)"
              value={server.name ?? ""}
              onChange={(e) => change(setIn(server, ["name"], e.target.value || undefined))}
              sx={{ minWidth: 240 }}
            />
          )}
        </>
      )}
    </Rows>
  ),
  required: ({ field, value, onChange }) => (
    <Rows label={field.label} value={value} onChange={onChange} added={{ name: "", url: "" }} addLabel="Add server">
      {(server, change) => (
        <>
          <TextField
            size="small"
            label="Name"
            value={server.name}
            onChange={(e) => change({ ...server, name: e.target.value })}
            sx={{ minWidth: 160 }}
          />
          <ServerValue server={server} kinds={["url", "command"]} onChange={change} />
        </>
      )}
    </Rows>
  ),
  hooks: ({ field, value, onChange }) => (
    <Rows
      label={field.label}
      value={value}
      onChange={onChange}
      added={{ event: field.events[0][0], command: "" }}
      addLabel="Add hook"
    >
      {(hook, change) => (
        <>
          <Choice
            label="Event"
            options={field.events}
            value={hook.event}
            onChange={(event) => change({ ...hook, event })}
            sx={{ minWidth: 180 }}
          />
          <TextField
            size="small"
            fullWidth
            multiline
            label="Command"
            value={hook.command}
            onChange={(e) => change({ ...hook, command: e.target.value })}
          />
          <TextField
            size="small"
            type="number"
            label="Timeout (seconds)"
            value={hook.timeout_seconds ?? ""}
            onChange={(e) =>
              change(setIn(hook, ["timeout_seconds"], e.target.value === "" ? undefined : Math.trunc(Number(e.target.value))))
            }
            slotProps={{ inputLabel: { shrink: true } }}
            sx={{ minWidth: 150 }}
          />
        </>
      )}
    </Rows>
  ),
};

const LISTS = ["lines", "servers", "required"];

const Field = ({ field, section, base, onChange }) => {
  if (!fits(field, section)) {
    return (
      <Alert severity="info">
        {field.label}: the form cannot show this value. Edit it in the JSON view.
      </Alert>
    );
  }
  const { value } = lookup(section, field.path);
  const Input = INPUTS[field.kind];
  if (!field.only) {
    // An empty list says the same as none.
    const change = (next) => onChange(LISTS.includes(field.kind) && next.length === 0 ? undefined : next);
    return <Input field={field} value={value} base={lookup(base, field.path).value} onChange={change} />;
  }
  // Here an empty list allows nothing, and none allows everything.
  return (
    <Box>
      <FormControlLabel
        control={<Checkbox checked={value !== undefined} onChange={(e) => onChange(e.target.checked ? [] : undefined)} />}
        label={field.only}
      />
      {value !== undefined && <Input field={field} value={value} onChange={onChange} />}
    </Box>
  );
};

const PolicySection = ({ def, doc, base, onChange }) => {
  const section = doc[def.key];
  const { isEnterprise } = useEdition();
  const removed = useRef(null);
  const start = (!isEnterprise && def.communityStart) || def.start;
  if (!sectionFits(section)) {
    return (
      <Section title={def.title}>
        <Alert severity="info">The form cannot show this section. Edit it in the JSON view.</Alert>
      </Section>
    );
  }
  const state = section === undefined ? "none" : section.enforcement || "default";
  const setState = (next) => {
    if (next === "none") {
      removed.current = section;
      onChange(undefined);
    } else {
      onChange({ ...(section ?? removed.current ?? start), enforcement: next });
    }
  };
  const unavailable = def.enterprise && !isEnterprise;
  const notice = def.notice?.(doc);
  const unknown = unknownKeys(section, [["enforcement"], ...def.fields.map((f) => f.path)]);
  return (
    <Section
      title={def.title}
      description={def.description}
      data-testid={`section-${def.key}`}
      actions={
        <Choice
          aria-label={def.title}
          slotProps={{ select: { native: true }, htmlInput: { "aria-label": `${def.title}: enforcement` } }}
          options={[
            ["none", "Not managed"],
            ["default", unavailable ? "Default (Enterprise)" : "Default, users may change it", unavailable],
            ["lock", isEnterprise ? "Locked" : "Locked (Enterprise)", !isEnterprise],
          ]}
          value={state}
          onChange={setState}
          sx={{ ml: 2, width: 260 }}
        />
      }
    >
      {section !== undefined && (
        <Stack spacing={2}>
          {notice && <Alert severity="warning">{notice}</Alert>}
          {def.fields.map((field) => (
            <Field
              key={field.path.join(".")}
              field={field}
              section={section}
              base={base}
              onChange={(value) => onChange(setIn(section, field.path, value))}
            />
          ))}
          {unknown.length > 0 && (
            <Alert severity="info">Only in the JSON view, and kept as it is: {unknown.join(", ")}</Alert>
          )}
        </Stack>
      )}
    </Section>
  );
};

/**
 * The sections of a policy document. It only replaces what the user edits;
 * what it cannot show stays in the document. base is the published version.
 */
const PolicyForm = ({ doc, base, onChange }) => {
  const unknown = unknownKeys(doc, [["schema_version"], ...SECTIONS.map((s) => [s.key])]);
  return (
    <Stack spacing={2}>
      {unknown.length > 0 && (
        <Alert severity="info">Only in the JSON view, and kept as it is: {unknown.join(", ")}</Alert>
      )}
      {SECTIONS.map((def) => (
        <PolicySection
          key={def.key}
          def={def}
          doc={doc}
          base={base?.[def.key]}
          onChange={(section) => onChange(setIn(doc, [def.key], section))}
        />
      ))}
    </Stack>
  );
};

export default PolicyForm;
