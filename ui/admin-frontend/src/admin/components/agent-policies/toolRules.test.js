import { ID_PATTERN, MAX_ID, changeRule, idProblem, ruleHints, suggestId, uncheckedWarning } from "./toolRules";

const hint = (rule, outcome = "deny") => ruleHints({ rule, outcome })
  .map(({ text, suggested = "" }) => `${text} ${suggested}`.trim())
  .join("\n");

describe("tool rule hints", () => {
  it("suggests a pattern for an option at any place", () => {
    expect(hint("shell:git push --force*")).toContain("shell:git push *--force*");
    for (const fine of ["shell:git push *--force*", "shell:git push *", "shell:npm run build", "shell:git-lfs", "shell:", ""]) {
      expect(hint(fine)).toBe("");
    }
    expect(hint("shell:git push --force*", "allow")).toBe("");
  });

  it("suggests a second rule for a short option, which can be part of a name", () => {
    expect(hint("shell:git push -f*")).toMatch(/add a second rule: shell:git push \* -f\*$/);
    expect(hint("shell:rm -rf *", "ask")).toMatch(/add a second rule: shell:rm \* -rf\*$/);
    expect(hint("shell:git push * -f*")).toBe("");
  });

  it("says what a read rule does not cover", () => {
    expect(hint("read:**/.env")).toContain("not a shell command");
    expect(hint("read:**/.env", "allow")).toBe("");
    expect(hint("write:**/.env")).toBe("");
  });

  it("says when an allow with a wildcard has no effect", () => {
    for (const rule of ["shell:docker exec *", "shell:docker compose run web *", "shell:ssh *", "shell:ssh*", "shell:kubectl exec pod -- *"]) {
      expect(hint(rule, "allow")).toContain("Only a rule for the exact command");
      expect(hint(rule, "deny")).not.toContain("exact command");
    }
    for (const fine of ["shell:docker exec web ls", "shell:docker ps *", "shell:sudo *", "shell:sshd-status *", "read:**"]) {
      expect(hint(fine, "allow")).toBe("");
    }
  });

  it("speaks of commands only for shell rules", () => {
    expect(uncheckedWarning({ rule: "shell:rm *" })).toContain("those that contain code");
    expect(uncheckedWarning({ rule: "read:**/.env" })).toContain("every search in a folder");
    expect(uncheckedWarning({ rule: "read:**/.env" })).not.toContain("commands");
    expect(uncheckedWarning({ rule: "mcp:jira/*" })).toContain("ordinary calls");
  });
});

describe("tool rule IDs", () => {
  it("suggests one that is valid and free", () => {
    expect(suggestId("shell:git push *--force*", [])).toBe("git-push-force");
    expect(suggestId("read:**/.env", [])).toBe("read-env");
    expect(suggestId("mcp:jira/delete_*", ["mcp-jira-delete"])).toBe("mcp-jira-delete-2");
    expect(suggestId("shell:*", [])).toBe("shell");
    expect(suggestId("", [""])).toBe("");
    const long = suggestId(`shell:${"a ".repeat(200)}`, ["a"]);
    expect(long.length).toBeLessThanOrEqual(MAX_ID);
    expect(long).toMatch(ID_PATTERN);
  });

  it("follows the rule until it is edited or published", () => {
    const rules = [{ id: "", rule: "", outcome: "deny" }];
    const typed = changeRule(rules, 0, { rule: "shell:rm *" });
    expect(typed[0].id).toBe("rm");
    expect(changeRule(typed, 0, { rule: "shell:dd *" })[0].id).toBe("dd");
    expect(changeRule(typed, 0, { rule: "shell:dd *" }, true)[0].id).toBe("rm");
    const named = changeRule(typed, 0, { id: "mine" });
    expect(changeRule(named, 0, { rule: "shell:dd *" })[0].id).toBe("mine");
  });

  it("names the problem of an ID", () => {
    const of = (id, other = "x") => idProblem([{ id: other }, { id }], 1);
    expect(of("a.b-c_1")).toBe("");
    expect(of("a".repeat(MAX_ID))).toBe("");
    for (const id of ["", "-a", "a-", "a b", "é", "a".repeat(MAX_ID + 1), "x"]) expect(of(id)).not.toBe("");
  });
});
