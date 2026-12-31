import { agentVerifications } from "./agentVerificationModel";

const TYPE = "tyk.identity.agent_type.id";
const SOURCE = "tyk.identity.agent_type.source";

const call = (agent, source, type = "claude_code", kind = "llm_inference") => ({
  kind,
  agent_id: agent,
  attributes: { ...(type && { [TYPE]: type }), ...(source && { [SOURCE]: source }) },
});
const tool = { id: "a", name: "claude_code", declared: true };
const of = (agents, spans, complete) => Object.fromEntries(agentVerifications(agents, spans, complete));

describe("agentVerifications", () => {
  it.each([
    ["a sign-in token", [call("a", "token")], "verified"],
    ["a registered agent's credential", [call("a", "registry"), call("a", "token")], "verified"],
    ["the client's headers", [call("a", "detected")], "declared"],
    ["the agent type header", [call("a", "declared")], "declared"],
    ["not all calls", [call("a", "token"), call("a", "detected")], "declared"],
    ["a source not recorded on one call", [call("a", "token"), call("a", "")], "declared"],
    ["no calls", [], "unknown"],
    ["a step that is not a model call", [call("a", "token", "claude_code", "tool_call")], "unknown"],
    ["another verified type", [call("a", "token", "codex")], "declared"],
  ])("goes by how the type of all calls was established: %s", (_, spans, want) => {
    expect(of([tool], spans)).toEqual({ a: want });
  });

  it("knows Codex by the name tracing gives it", () => {
    expect(of([{ ...tool, name: "codex_cli" }], [call("a", "token", "codex")])).toEqual({ a: "verified" });
  });

  it("does not take a name of the client's own for verified, whatever the type", () => {
    expect(of([{ ...tool, name: "payroll-bot" }], [call("a", "token")])).toEqual({ a: "declared" });
    expect(of([{ ...tool, name: "coding" }], [call("a", "registry", "coding")])).toEqual({ a: "declared" });
  });

  it("keeps the state of each of several agents", () => {
    const agents = [tool, { id: "b", name: "codex_cli", declared: true }, { id: "c", name: "opencode", declared: true }, { id: "d", name: "Agent 4", declared: false }];
    const spans = [call("a", "token"), call("b", "detected", "codex"), call("c", "registry", "opencode"), call("d", "token")];
    expect(of(agents, spans)).toEqual({ a: "verified", b: "declared", c: "verified" });
  });

  it("counts a sub-agent's calls for the tool that ran it, and never its name as verified", () => {
    const sub = { id: "s", name: "claude_code", declared: true, parent_agent_id: "a" };
    expect(of([tool, sub], [call("a", "token"), call("s", "token")])).toEqual({ a: "verified", s: "declared" });
    expect(of([tool, sub], [call("a", "token"), call("s", "detected")])).toEqual({ a: "declared", s: "declared" });
  });

  it("ends on agents that name each other as parent", () => {
    const loop = [{ ...tool, parent_agent_id: "b" }, { id: "b", name: "x", declared: true, parent_agent_id: "a" }];
    expect(of(loop, [call("a", "token")])).toEqual({ a: "declared", b: "declared" });
  });

  it("does not say verified before all steps are loaded, but says not verified at once", () => {
    expect(of([tool], [call("a", "token")], false)).toEqual({ a: "partly" });
    expect(of([tool], [], false)).toEqual({ a: "unknown" });
    expect(of([tool], [call("a", "detected")], false)).toEqual({ a: "declared" });
  });
});
