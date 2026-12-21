import apiClient from "../utils/apiClient";
import { getLastSeen } from "./agentIdentityService";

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
