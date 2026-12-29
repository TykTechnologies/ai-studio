import {
  affectsGatewayConfig,
  isConfigSave,
  notifyConfigChanged,
  registerSyncStatusRefresh,
  __resetForTests,
} from "./configSyncNotifier";

describe("affectsGatewayConfig", () => {
  it("matches mutating requests to gateway-affecting resources", () => {
    expect(affectsGatewayConfig("post", "/filters")).toBe(true);
    expect(affectsGatewayConfig("patch", "/llms/3")).toBe(true);
    expect(affectsGatewayConfig("delete", "/tools/7")).toBe(true);
    expect(affectsGatewayConfig("PATCH", "/apps/1?x=1")).toBe(true);
  });

  it("ignores reads", () => {
    expect(affectsGatewayConfig("get", "/llms")).toBe(false);
  });

  it("ignores resources the gateways do not consume", () => {
    expect(affectsGatewayConfig("post", "/users")).toBe(false);
    expect(affectsGatewayConfig("patch", "/branding")).toBe(false);
  });

  it("does not treat pushing configuration as a config change", () => {
    // Otherwise a push would schedule a refresh that races its own result.
    expect(affectsGatewayConfig("post", "/edges/reload-all")).toBe(false);
  });
});

describe("isConfigSave", () => {
  it("counts creating, changing and deleting edge-consumed objects", () => {
    expect(isConfigSave("post", "/llms")).toBe(true);
    expect(isConfigSave("patch", "/filters/4")).toBe(true);
    expect(isConfigSave("put", "/llms/3/plugins/2/config")).toBe(true);
    expect(isConfigSave("post", "/catalogues/1/llms")).toBe(true);
    expect(isConfigSave("delete", "/tools/7")).toBe(true);
    expect(isConfigSave("patch", "/plugins/9")).toBe(true);
    expect(isConfigSave("post", "/agent-types")).toBe(true);
    expect(isConfigSave("put", "/agent-types/my-agent")).toBe(true);
    expect(isConfigSave("delete", "/agent-types/my-agent")).toBe(true);
  });

  it("uses the same resource list as the sync-status refresh", () => {
    expect(isConfigSave("post", "/users")).toBe(false);
    expect(isConfigSave("get", "/llms")).toBe(false);
    expect(isConfigSave("post", "/edges/reload-all")).toBe(false);
  });

  it("does not count a filter test run or a plugin's RPC calls as a save", () => {
    expect(affectsGatewayConfig("post", "/filters/test")).toBe(true);
    expect(isConfigSave("post", "/filters/test")).toBe(false);
    expect(isConfigSave("post", "/plugins/9/rpc/list_assets")).toBe(false);
  });

  it("does not count an agent's status change, which edges get without a push", () => {
    ["suspend", "reactivate", "revoke"].forEach((action) => {
      expect(affectsGatewayConfig("post", `/apps/9/${action}`)).toBe(true);
      expect(isConfigSave("post", `/apps/9/${action}`)).toBe(false);
    });
    expect(isConfigSave("patch", "/apps/9")).toBe(true);
  });

  it("does not count switching an App's key or deciding its approval, which edges get without a push", () => {
    ["activate-credential", "deactivate-credential", "token-binding/approve", "token-binding/reject"].forEach((action) => {
      expect(affectsGatewayConfig("post", `/apps/9/${action}`)).toBe(true);
      expect(isConfigSave("post", `/apps/9/${action}`)).toBe(false);
    });
    // Other changes of an App still do.
    expect(isConfigSave("post", "/apps")).toBe(true);
    expect(isConfigSave("patch", "/apps/9")).toBe(true);
    expect(isConfigSave("delete", "/apps/9")).toBe(true);
  });

  it("does not count binding or unbinding an App's identity, which edges get without a push", () => {
    [["put", "token-binding"], ["delete", "token-binding"], ["post", "bindings"], ["delete", "bindings/3"]].forEach(([method, path]) => {
      expect(affectsGatewayConfig(method, `/apps/9/${path}`)).toBe(true);
      expect(isConfigSave(method, `/apps/9/${path}`)).toBe(false);
    });
  });
});

describe("notifyConfigChanged", () => {
  beforeEach(() => {
    jest.useFakeTimers();
    __resetForTests();
  });
  afterEach(() => {
    jest.useRealTimers();
  });

  it("does nothing when no refresh is registered", () => {
    expect(() => notifyConfigChanged()).not.toThrow();
    jest.runAllTimers();
  });

  it("coalesces a burst of saves into one refresh", () => {
    // A catalog form issues one request per member; that should not produce
    // one sync-status fetch per member.
    const refresh = jest.fn();
    registerSyncStatusRefresh(refresh);

    notifyConfigChanged();
    notifyConfigChanged();
    notifyConfigChanged();
    jest.runAllTimers();

    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it("stops calling a refresh that has been unregistered", () => {
    const refresh = jest.fn();
    const unregister = registerSyncStatusRefresh(refresh);
    unregister();

    notifyConfigChanged();
    jest.runAllTimers();

    expect(refresh).not.toHaveBeenCalled();
  });

  it("tells the refresh whether any request in the burst was a save", () => {
    const refresh = jest.fn();
    registerSyncStatusRefresh(refresh);

    notifyConfigChanged({ saved: false });
    notifyConfigChanged({ saved: true });
    notifyConfigChanged();
    jest.runAllTimers();
    expect(refresh).toHaveBeenCalledWith({ saved: true });

    notifyConfigChanged();
    jest.runAllTimers();
    expect(refresh).toHaveBeenLastCalledWith({ saved: false });
  });
});
