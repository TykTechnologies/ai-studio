import apiClient from "../utils/apiClient";
import { getLastSeen, listBindings } from "./agentIdentityService";

jest.mock("../utils/apiClient");

// The detail page's last seen is the agents list's figure: the same
// /analytics/app-activity row, which counts proxy logs and MCP calls.
describe("getLastSeen", () => {
  beforeEach(() => jest.clearAllMocks());

  it("reads the App's app-activity row, as the agents list does", async () => {
    apiClient.get.mockResolvedValue({
      data: { data: [{ app_id: 9, last_seen: "2026-12-14T09:30:00Z" }], last_seen_shown: true },
    });
    await expect(getLastSeen("9")).resolves.toBe("2026-12-14T09:30:00Z");
    expect(apiClient.get).toHaveBeenCalledWith("/analytics/app-activity", { params: { app_ids: "9" } });
    expect(apiClient.get).toHaveBeenCalledTimes(1);
  });

  it("is null when the App was not seen or is not in the answer", async () => {
    apiClient.get.mockResolvedValue({ data: { data: [{ app_id: 9, last_seen: null }], last_seen_shown: true } });
    await expect(getLastSeen(9)).resolves.toBeNull();
    apiClient.get.mockResolvedValue({ data: { data: [], last_seen_shown: true } });
    await expect(getLastSeen(9)).resolves.toBeNull();
  });
});

// An App's own key identifies it without a stored binding.
describe("listBindings", () => {
  const spiffe = { id: 3, kind: "spiffe", value: "spiffe://x/y", assurance_levels: ["attested"] };
  const key = { id: 4, kind: "key", value: "31", assurance_levels: ["key"] };
  const own = { assurance_levels: ["key"], switched_off: true };

  it.each([
    ["puts the own key first", { data: [spiffe], own_key: own }, [{ kind: "key", own_key: true, assurance_levels: ["key"], switched_off: true }, spiffe]],
    ["shows a key with a stored binding once", { data: [spiffe, key], own_key: own }, [spiffe, key]],
    ["adds nothing without a key", { data: [spiffe] }, [spiffe]],
  ])("%s", async (_, data, want) => {
    apiClient.get.mockResolvedValue({ data });
    await expect(listBindings(9)).resolves.toEqual(want);
  });
});
