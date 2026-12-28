import React from "react";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import ModelPriceForm from "./ModelPriceForm";
import ModelPriceDetail from "./ModelPriceDetail";
import apiClient from "../../utils/apiClient";

jest.mock("../../utils/apiClient");
jest.mock("../../../components/unsaved-changes", () => ({
  useUnsavedForm: () => ({ markSaved: jest.fn() }),
  useConfirmNavigation: () => (fn) => fn(),
}));

const mockNavigate = jest.fn();
jest.mock("react-router-dom", () => ({
  ...jest.requireActual("react-router-dom"),
  useNavigate: () => mockNavigate,
}));

const stored = (cacheWrite1h, vendor = "bedrock") => ({
  data: {
    data: {
      type: "model-prices",
      id: "7",
      attributes: {
        model_name: "anthropic.claude-sonnet-4-5",
        vendor,
        cpt: 0.000015,
        cpit: 0.000003,
        cache_write_pt: 0.00000375,
        cache_write_1h_pt: cacheWrite1h,
        cache_read_pt: 0.0000003,
        currency: "USD",
      },
    },
  },
});

const renderAt = (path, element) =>
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/admin/model-prices/:id/edit" element={element} />
          <Route path="/admin/model-prices/:id" element={element} />
        </Routes>
      </MemoryRouter>
    </ThemeProvider>
  );

const field1h = () => screen.getByLabelText(/Cost per Million Cache Write Tokens, 1 Hour/);

describe("Model price 1 hour cache write price (TAS-47)", () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it("shows the stored 1 hour price per million and saves the edit per token", async () => {
    apiClient.get.mockResolvedValue(stored(0.000006));
    apiClient.patch.mockResolvedValue({ data: {} });
    renderAt("/admin/model-prices/7/edit", <ModelPriceForm />);

    await waitFor(() => expect(Number(field1h().value)).toBeCloseTo(6, 9));
    fireEvent.change(field1h(), { target: { value: "7.5" } });
    fireEvent.click(screen.getByRole("button", { name: "Update Model Price" }));

    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [url, body] = apiClient.patch.mock.calls[0];
    expect(url).toBe("/model-prices/7");
    expect(body.data.attributes.cache_write_1h_pt).toBeCloseTo(0.0000075, 15);
    expect(body.data.attributes.cache_write_pt).toBeCloseTo(0.00000375, 15);
  });

  it("sends the 1 hour price with update and recalculate", async () => {
    apiClient.get.mockResolvedValue(stored(0));
    apiClient.patch.mockResolvedValue({ data: {} });
    renderAt("/admin/model-prices/7/edit", <ModelPriceForm />);

    await waitFor(() => expect(Number(field1h().value)).toBe(0));
    fireEvent.change(field1h(), { target: { value: "6" } });
    fireEvent.click(screen.getByRole("button", { name: "update and recalculate" }));
    fireEvent.click(await screen.findByRole("button", { name: "confirm recalculation" }));

    await waitFor(() => expect(apiClient.patch).toHaveBeenCalled());
    const [url, body] = apiClient.patch.mock.calls[0];
    expect(url).toBe("/model-prices/7/recalculate");
    expect(body.data.attributes.cache_write_1h_pt).toBeCloseTo(0.000006, 15);
  });

  it("shows a set 1 hour price per million on the details page", async () => {
    apiClient.get.mockResolvedValue(stored(0.000006));
    renderAt("/admin/model-prices/7", <ModelPriceDetail />);
    expect(await screen.findByText("6.00 USD")).toBeInTheDocument();
  });

  it("says an unset 1 hour price bills at the cache write price", async () => {
    apiClient.get.mockResolvedValue(stored(0));
    renderAt("/admin/model-prices/7", <ModelPriceDetail />);
    expect(await screen.findByText(/^Not set: 1-hour cache writes are billed at the cache write price, or at the input price if that is not set either, so their recorded cost is too low/)).toBeInTheDocument();
  });

  it("names OpenAI's price after its 12 hour cache writes", async () => {
    apiClient.get.mockResolvedValue(stored(0, "openai"));
    const { unmount } = renderAt("/admin/model-prices/7/edit", <ModelPriceForm />);
    const field = await screen.findByLabelText(/Cost per Million Cache Write Tokens, 12 Hours/);
    const unset = /^Not set: 12-hour cache writes are billed at the cache write price, or at the input price if that is not set either, so their recorded cost is too low/;
    expect(screen.getByText(unset)).toBeInTheDocument();
    fireEvent.change(field, { target: { value: "0.5" } });
    expect(screen.queryByText(unset)).not.toBeInTheDocument();
    unmount();

    const view = renderAt("/admin/model-prices/7", <ModelPriceDetail />);
    expect(await screen.findByText("Cost per Million Cache Write Tokens, 12 Hours:")).toBeInTheDocument();
    expect(screen.getByText(unset)).toBeInTheDocument();
    view.unmount();

    apiClient.get.mockResolvedValue(stored(0, "ollama"));
    renderAt("/admin/model-prices/7", <ModelPriceDetail />);
    expect(await screen.findByText("Not set")).toBeInTheDocument();
  });

  it("says that unset cache prices bill at the input price", async () => {
    const write = "Not set: cache writes are billed at the input price, so their recorded cost can be too low.";
    const read = "Not set: cache reads are billed at the input price, so their recorded cost can be too high.";
    const unset = stored(0);
    Object.assign(unset.data.data.attributes, { cache_write_pt: 0, cache_read_pt: 0 });
    apiClient.get.mockResolvedValue(unset);
    const view = renderAt("/admin/model-prices/7", <ModelPriceDetail />);
    expect(await screen.findByText(write)).toBeInTheDocument();
    expect(screen.getByText(read)).toBeInTheDocument();
    expect(screen.queryByText("0.00 USD")).not.toBeInTheDocument();
    view.unmount();

    renderAt("/admin/model-prices/7/edit", <ModelPriceForm />);
    expect(await screen.findByText(write)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(/Cache Write Tokens(?!,)/), { target: { value: "3.75" } });
    expect(screen.queryByText(write)).not.toBeInTheDocument();
    expect(screen.getByText(read)).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(/Cache Read Tokens/), { target: { value: "0.3" } });
    expect(screen.queryByText(read)).not.toBeInTheDocument();
  });

  it("shows set cache prices per million on the details page", async () => {
    apiClient.get.mockResolvedValue(stored(0));
    renderAt("/admin/model-prices/7", <ModelPriceDetail />);
    expect(await screen.findByText("3.75 USD")).toBeInTheDocument();
    expect(screen.getByText("0.30 USD")).toBeInTheDocument();
  });
});
