import { spendAnomalyService, mySpendAnomalyService } from "./spendAnomalyService";
import apiClient from "../utils/apiClient";
import pubClient from "../utils/pubClient";

describe("spendAnomalyService", () => {
  afterEach(() => jest.restoreAllMocks());

  it("lists with the filters as query params and returns data and meta", async () => {
    const meta = { total_count: 1, total_pages: 1, page_size: 10, page_number: 1 };
    jest.spyOn(apiClient, "get").mockResolvedValueOnce({ data: { data: [{ id: "1" }], meta } });
    const params = { status: "open", sort: "-excess", page: 1 };
    await expect(spendAnomalyService.list(params)).resolves.toEqual({ data: [{ id: "1" }], meta });
    expect(apiClient.get).toHaveBeenCalledWith("/spend-anomalies", { params });
  });

  it("tolerates a list without data or meta", async () => {
    jest.spyOn(apiClient, "get").mockResolvedValueOnce({ data: {} });
    await expect(spendAnomalyService.list()).resolves.toEqual({ data: [], meta: {} });
    expect(apiClient.get).toHaveBeenCalledWith("/spend-anomalies", { params: {} });
  });

  it("gets one anomaly", async () => {
    jest.spyOn(apiClient, "get").mockResolvedValueOnce({ data: { data: { id: "7", series: [] } } });
    await expect(spendAnomalyService.get(7)).resolves.toEqual({ id: "7", series: [] });
    expect(apiClient.get).toHaveBeenCalledWith("/spend-anomalies/7");
  });

  it("acts with the action and reason as attributes", async () => {
    jest.spyOn(apiClient, "patch").mockResolvedValueOnce({ data: { data: { id: "7" } } });
    await spendAnomalyService.act(7, "expected", "launch day");
    expect(apiClient.patch).toHaveBeenCalledWith("/spend-anomalies/7", {
      data: { attributes: { action: "expected", reason: "launch day" } },
    });
    jest.spyOn(apiClient, "patch").mockResolvedValueOnce({ data: { data: { id: "7" } } });
    await spendAnomalyService.act(7, "resolve");
    expect(apiClient.patch).toHaveBeenLastCalledWith("/spend-anomalies/7", {
      data: { attributes: { action: "resolve", reason: "" } },
    });
  });

  it("reads and replaces the settings", async () => {
    jest.spyOn(apiClient, "get").mockResolvedValueOnce({ data: { data: { id: "1" } } });
    await expect(spendAnomalyService.getSettings()).resolves.toEqual({ id: "1" });
    expect(apiClient.get).toHaveBeenCalledWith("/spend-anomaly-settings");
    jest.spyOn(apiClient, "put").mockResolvedValueOnce({ data: { data: { id: "1" } } });
    await spendAnomalyService.putSettings({ enabled: true });
    expect(apiClient.put).toHaveBeenCalledWith("/spend-anomaly-settings", { data: { attributes: { enabled: true } } });
  });

  it("manages mutes", async () => {
    jest.spyOn(apiClient, "get").mockResolvedValueOnce({ data: { data: [], meta: {} } });
    await spendAnomalyService.listMutes({ status: "active" });
    expect(apiClient.get).toHaveBeenCalledWith("/spend-anomaly-mutes", { params: { status: "active" } });

    jest.spyOn(apiClient, "post").mockResolvedValueOnce({ data: { data: { id: "3" } } });
    await expect(spendAnomalyService.createMute({ scope_type: "org", reason: "migration" })).resolves.toEqual({ id: "3" });
    expect(apiClient.post).toHaveBeenCalledWith("/spend-anomaly-mutes", {
      data: { attributes: { scope_type: "org", reason: "migration" } },
    });

    jest.spyOn(apiClient, "patch").mockResolvedValueOnce({ data: { data: { id: "3" } } });
    await spendAnomalyService.updateMute(3, { reason: "longer" });
    expect(apiClient.patch).toHaveBeenCalledWith("/spend-anomaly-mutes/3", { data: { attributes: { reason: "longer" } } });

    jest.spyOn(apiClient, "delete").mockResolvedValueOnce({ data: { data: { id: "3" } } });
    await expect(spendAnomalyService.cancelMute(3)).resolves.toEqual({ id: "3" });
    expect(apiClient.delete).toHaveBeenCalledWith("/spend-anomaly-mutes/3");
  });
});

describe("mySpendAnomalyService", () => {
  afterEach(() => jest.restoreAllMocks());

  it("lists, gets and acknowledges under /common", async () => {
    jest.spyOn(pubClient, "get").mockResolvedValueOnce({ data: { data: [], meta: { total_count: 0 } } });
    await expect(mySpendAnomalyService.list({ status: "open" })).resolves.toEqual({ data: [], meta: { total_count: 0 } });
    expect(pubClient.get).toHaveBeenCalledWith("/common/spend-anomalies", { params: { status: "open" } });

    jest.spyOn(pubClient, "get").mockResolvedValueOnce({ data: { data: { id: "5" } } });
    await expect(mySpendAnomalyService.get("5")).resolves.toEqual({ id: "5" });
    expect(pubClient.get).toHaveBeenLastCalledWith("/common/spend-anomalies/5");

    jest.spyOn(pubClient, "post").mockResolvedValueOnce({ data: { data: { id: "5", attributes: { status: "acknowledged" } } } });
    await mySpendAnomalyService.acknowledge(5, "on it");
    expect(pubClient.post).toHaveBeenCalledWith("/common/spend-anomalies/5/acknowledge", {
      data: { attributes: { reason: "on it" } },
    });
  });
});
