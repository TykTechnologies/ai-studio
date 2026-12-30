import { NEW_POLICY, SECTIONS, fits, format, lookup, parse, sectionFits, setIn, toLines, unknownKeys } from "./policyDocument";
import { ID_PATTERN, MAX_ID, MAX_REASON } from "./toolRules";
import schema from "../../../../../../pkg/agentpolicy/policy_v1.schema.json";

const field = (section, path) => SECTIONS.find((s) => s.key === section).fields.find((f) => f.path.join(".") === path);

describe("policyDocument", () => {
  it("sets one value and keeps all others", () => {
    const doc = { schema_version: 1, sandbox: { mode: "off", network: { deny: ["a.example"], later: 1 } }, extra: [1] };
    expect(setIn(doc, ["sandbox", "network", "deny"], undefined)).toEqual({
      schema_version: 1,
      sandbox: { mode: "off", network: { later: 1 } },
      extra: [1],
    });
    expect(setIn(doc, ["models"], { default: "m" })).toEqual({ ...doc, models: { default: "m" } });
    expect(doc.sandbox.network.deny).toEqual(["a.example"]);
  });

  it("removes objects that it empties, and keeps empty lists", () => {
    expect(setIn({ mode: "off", network: { allow: [] } }, ["network", "allow"], undefined)).toEqual({ mode: "off" });
    expect(setIn({ mode: "off" }, ["network", "allow"], [])).toEqual({ mode: "off", network: { allow: [] } });
    expect(setIn({ mode: "off" }, ["network", "allow"], undefined)).toEqual({ mode: "off" });
  });

  it("finds what the form has no field for", () => {
    const paths = [["mode"], ["network", "allow"]];
    expect(unknownKeys({ mode: "off", later: 1, network: { allow: [], other: [] } }, paths)).toEqual(["later", "network.other"]);
    expect(unknownKeys(undefined, paths)).toEqual([]);
  });

  it("tells values that the form cannot show", () => {
    expect(lookup({ network: "all" }, ["network", "allow"])).toEqual({ reachable: false });
    expect(fits(field("sandbox", "network.allow"), { network: "all" })).toBe(false);
    expect(fits(field("sandbox", "network.allow"), {})).toBe(true);
    expect(fits(field("sandbox", "mode"), { mode: "later" })).toBe(false);
    expect(fits(field("permissions", "deny"), { deny: ["read:a\nb"] })).toBe(false);
    expect(fits(field("permissions", "deny"), { deny: [" read:a"] })).toBe(false);
    expect(fits(field("permissions", "deny"), { deny: [""] })).toBe(false);
    expect(fits(field("permissions", "deny"), { deny: ["read:a"] })).toBe(true);
    const allow = field("mcp", "allow");
    expect(fits(allow, { allow: [{ name: "a" }, { command: ["npx", "x"] }] })).toBe(true);
    expect(fits(allow, { allow: [{ name: "a", url: "b" }, { name: "a", command: ["b"] }] })).toBe(true);
    expect(fits(allow, { allow: [{ url: "a", command: ["b"] }] })).toBe(false);
    expect(fits(allow, { allow: [{ name: "a", url: "b", command: ["c"] }] })).toBe(false);
    expect(fits(allow, { allow: [{ name: 1, url: "b" }] })).toBe(false);
    expect(fits(field("mcp", "deny"), { deny: [{ name: "claude.ai Slack" }] })).toBe(true);
    expect(fits(field("mcp", "deny"), { deny: [{ name: "a", url: "b" }] })).toBe(false);
    expect(fits(allow, { allow: [{ command: "npx" }] })).toBe(false);
    expect(fits(allow, { allow: [{}] })).toBe(false);
    const required = field("mcp", "required");
    expect(fits(required, { required: [{ name: "a", url: "b" }] })).toBe(true);
    expect(fits(required, { required: [{ name: "a" }] })).toBe(false);
    expect(fits(required, { required: [{ url: "a", command: ["b"] }] })).toBe(false);
    const hooks = field("hooks", "commands");
    expect(fits(hooks, { commands: [{ event: "stop", command: "a\nb", timeout_seconds: 5 }] })).toBe(true);
    expect(fits(hooks, { commands: [{ event: "later", command: "a" }] })).toBe(false);
    expect(sectionFits({ enforcement: "later" })).toBe(false);
    expect(sectionFits(null)).toBe(false);
  });

  it("reads one entry per line", () => {
    expect(toLines(" a \n\n b c\n")).toEqual(["a", "b c"]);
  });

  it("tells tool rules that the form cannot show", () => {
    const rules = field("tool_rules", "rules");
    const ok = { id: "a", rule: "shell:a", outcome: "deny" };
    expect(fits(rules, { rules: [ok, { ...ok, reason: "a\nb", mode: "log_only", on_unavailable: "allow" }] })).toBe(true);
    for (const bad of [{ id: "a", rule: "shell:a" }, { ...ok, outcome: "later" }, { ...ok, mode: "later" }, { ...ok, on_unavailable: "ask" }, { ...ok, later: 1 }, { ...ok, id: 1 }, { ...ok, rule: "a\nb" }]) {
      expect(fits(rules, { rules: [bad] })).toBe(false);
    }
  });

  it("keeps the tool rules and the MCP mode through an edit in the form", () => {
    const tool_rules = {
      enforcement: "lock",
      rules: [{ id: "no-force-push", rule: "shell:git push *--force*", outcome: "deny", mode: "enforce", on_unavailable: "deny" }],
    };
    const text = JSON.stringify({ schema_version: 1, tool_rules, mcp: { mode: "log_only", deny: [{ name: "a" }] } });
    const { doc } = parse(text);
    expect(unknownKeys(doc, [["schema_version"], ...SECTIONS.map((s) => [s.key])])).toEqual([]);
    let next = setIn(doc, ["models"], { default: "m", enforcement: "default" });
    next = setIn(next, ["mcp"], setIn(next.mcp, ["deny"], [{ name: "b" }]));
    next = setIn(next, ["models"], undefined);
    expect(parse(format(next)).doc).toEqual({ schema_version: 1, tool_rules, mcp: { mode: "log_only", deny: [{ name: "b" }] } });
  });

  it("has a field for everything in the schema, except what is only in the JSON view", () => {
    expect(parse(NEW_POLICY).doc).toEqual({ schema_version: 1 });
    const { schema_version: _, ...sections } = schema.properties;
    const jsonOnly = ["mcp.mode"];
    expect(SECTIONS.map((s) => s.key)).toEqual(Object.keys(sections));
    SECTIONS.forEach((s) => {
      const paths = (props) =>
        Object.entries(props).flatMap(([key, p]) =>
          p.type === "object" ? paths(p.properties).map((rest) => `${key}.${rest}`) : [key],
        );
      const { enforcement: ___, ...props } = sections[s.key].properties;
      expect(s.fields.map((f) => f.path.join(".")).sort()).toEqual(
        paths(props)
          .filter((path) => !jsonOnly.includes(`${s.key}.${path}`))
          .sort(),
      );
      s.fields
        .filter((f) => f.kind === "select")
        .forEach((f) => expect(f.options.map(([id]) => id)).toEqual(props[f.path[0]].enum));
    });
    expect(field("hooks", "commands").events.map(([id]) => id)).toEqual(
      schema.properties.hooks.properties.commands.items.properties.event.enum,
    );
    const { id, outcome, reason, mode, on_unavailable, ...others } = schema.properties.tool_rules.properties.rules.items.properties;
    expect(Object.keys(others)).toEqual(["rule"]);
    const rules = field("tool_rules", "rules");
    expect(rules.outcomes.map(([o]) => o).sort()).toEqual([...outcome.enum].sort());
    expect(rules.modes.map(([m]) => m).sort()).toEqual([...schema.definitions.ruleMode.enum].sort());
    expect(mode.$ref).toBe("#/definitions/ruleMode");
    expect(on_unavailable.enum).toEqual(["allow", "deny"]);
    expect([ID_PATTERN.source, MAX_ID, MAX_REASON]).toEqual([id.pattern, id.maxLength, reason.maxLength]);
  });
});
