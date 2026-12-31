import apiClient from "../utils/apiClient";
import { codingSessionService } from "./codingSessionService";

jest.mock("../utils/apiClient");

describe("codingSessionService", () => {
  it("encodes the id in the path", async () => {
    apiClient.get.mockResolvedValue({ data: { data: [] } });
    await codingSessionService.get("a/b?c");
    await codingSessionService.calls("a/b?c", { page: 1 });
    await codingSessionService.traces("a/b?c");
    expect(apiClient.get.mock.calls.map(([url]) => url)).toEqual([
      "/analytics/coding-sessions/a%2Fb%3Fc",
      "/analytics/coding-sessions/a%2Fb%3Fc/calls",
      "/analytics/coding-sessions/a%2Fb%3Fc/traces",
    ]);
  });
});
