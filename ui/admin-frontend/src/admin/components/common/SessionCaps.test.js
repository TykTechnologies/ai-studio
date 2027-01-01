import React from "react";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import { ThemeProvider } from "@mui/material/styles";
import testTheme from "../../utils/testTheme";
import SessionCaps, { useSessionCaps } from "./SessionCaps";
import apiClient from "../../utils/apiClient";

jest.mock("../../utils/apiClient", () => ({ __esModule: true, default: { get: jest.fn(), put: jest.fn() } }));

const answer = (caps, more = { some_edges_without_session_caps: false }) => ({ data: { data: { caps, ...more } } });

const CAP = "Spend cap per coding session";
const AUTONOMOUS = "Spend cap per autonomous session";
let saved;
const Form = ({ disabled }) => {
  const caps = useSessionCaps("/projects/3");
  return (
    <>
      <SessionCaps caps={caps} disabled={disabled} />
      <button disabled={!caps.dirty || caps.invalid} onClick={async () => { saved = await caps.save(); }}>
        Save
      </button>
    </>
  );
};
const renderForm = (props) => render(<ThemeProvider theme={testTheme}><Form {...props} /></ThemeProvider>);
const type = (label, value) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const button = () => screen.getByRole("button", { name: "Save" });

beforeEach(() => {
  jest.clearAllMocks();
  saved = undefined;
});

describe("SessionCaps", () => {
  it("shows the cap, says who enforces it, and saves or removes it", async () => {
    apiClient.get.mockResolvedValue(answer([{ amount: 5 }]));
    apiClient.put.mockResolvedValueOnce(answer([{ amount: 8 }])).mockResolvedValueOnce(answer([]));
    renderForm();
    expect(await screen.findByLabelText(CAP)).toHaveValue("5");
    expect(apiClient.get).toHaveBeenCalledWith("/projects/3/session-caps");
    expect(screen.getByTestId("session-caps")).toHaveTextContent("Studio's own gateway does not");
    expect(screen.queryByTestId("session-caps-older-edges")).not.toBeInTheDocument();
    expect(button()).toBeDisabled();

    type(CAP, " 8 ");
    fireEvent.click(button());
    await waitFor(() => expect(saved).toBeNull());
    expect(apiClient.put).toHaveBeenCalledWith("/projects/3/session-caps", { caps: [{ amount: 8 }] });
    expect(button()).toBeDisabled();

    type(CAP, "");
    fireEvent.click(button());
    await waitFor(() => expect(apiClient.put).toHaveBeenLastCalledWith("/projects/3/session-caps", { caps: [] }));
    await waitFor(() => expect(button()).toBeDisabled());
  });

  it("keeps the cap for autonomous sessions apart, and saves both", async () => {
    const own = { amount: 2, autonomy_class: "autonomous" };
    apiClient.get.mockResolvedValue(answer([own]));
    apiClient.put.mockResolvedValueOnce(answer([{ amount: 5 }, own])).mockResolvedValueOnce(answer([{ amount: 5 }]));
    renderForm();
    expect(await screen.findByLabelText(CAP)).toHaveValue("");
    expect(screen.getByLabelText(AUTONOMOUS)).toHaveValue("2");
    expect(screen.getByTestId("session-caps")).toHaveTextContent("use a separate App or agent identity with a budget");

    type(CAP, "5");
    fireEvent.click(button());
    await waitFor(() => expect(saved).toBeNull());
    expect(apiClient.put).toHaveBeenCalledWith("/projects/3/session-caps", { caps: [{ amount: 5 }, own] });

    type(AUTONOMOUS, "");
    fireEvent.click(button());
    await waitFor(() => expect(apiClient.put).toHaveBeenLastCalledWith("/projects/3/session-caps", { caps: [{ amount: 5 }] }));
    await waitFor(() => expect(button()).toBeDisabled());
  });

  it("sends back a cap that it has no field for", async () => {
    const other = { amount: 3, autonomy_class: "supervised" };
    apiClient.get.mockResolvedValue(answer([{ amount: 5 }, other]));
    apiClient.put.mockResolvedValue(answer([{ amount: 8 }, other]));
    renderForm();
    await screen.findByLabelText(CAP);
    type(CAP, "8");
    fireEvent.click(button());
    await waitFor(() => expect(apiClient.put).toHaveBeenCalledWith("/projects/3/session-caps", { caps: [{ amount: 8 }, other] }));
  });

  it.each(["0", "-1", "abc", "1e999", "NaN"].flatMap((v) => [[v, CAP], [v, AUTONOMOUS]]))("refuses %s as %s", async (value, label) => {
    apiClient.get.mockResolvedValue(answer([]));
    renderForm();
    await screen.findByLabelText(label);
    type(label, value);
    expect(screen.getByText("Enter an amount above 0, or nothing.")).toBeInTheDocument();
    expect(button()).toBeDisabled();
  });

  it("names Microgateways that do not enforce them", async () => {
    apiClient.get.mockResolvedValue(answer([{ amount: 5 }], { some_edges_without_session_caps: true, edges_without_session_caps: [{ edge_id: "edge-old" }] }));
    renderForm();
    expect(await screen.findByTestId("session-caps-older-edges")).toHaveTextContent("edge-old");
  });

  it("tells what the server refused", async () => {
    apiClient.get.mockResolvedValue(answer([]));
    apiClient.put.mockRejectedValue({ response: { data: { errors: [{ detail: "no" }] } } });
    renderForm();
    await screen.findByLabelText(CAP);
    type(CAP, "2");
    fireEvent.click(button());
    await waitFor(() => expect(saved).toBe("no"));
  });

  it("shows nothing without a license, and is read-only when told so", async () => {
    apiClient.get.mockRejectedValue(new Error("402"));
    const { unmount } = renderForm();
    await waitFor(() => expect(apiClient.get).toHaveBeenCalled());
    expect(screen.queryByTestId("session-caps")).not.toBeInTheDocument();
    unmount();
    apiClient.get.mockResolvedValue(answer([]));
    renderForm({ disabled: true });
    expect(await screen.findByLabelText(CAP)).toBeDisabled();
    expect(screen.getByLabelText(AUTONOMOUS)).toBeDisabled();
  });

  it("saves a switch to a cheaper model", async () => {
    apiClient.get.mockResolvedValue(answer([{ amount: 5 }], { some_edges_without_session_caps: false, some_edges_without_budget_downgrade: true }));
    const on = { action: "downgrade", model: "small", hard_limit: 9 };
    apiClient.put.mockResolvedValue(answer([{ amount: 5, on_exhaustion: on }]));
    renderForm();
    fireEvent.change(await screen.findByTestId("session-caps-action"), { target: { value: "downgrade" } });
    expect(button()).toBeDisabled();
    expect(screen.getByTestId("session-caps-no-downgrade-edges")).toHaveTextContent("does not enforce budgets per user or agent type, or session caps, and before 2.3 not those of model providers");
    fireEvent.change(screen.getByTestId("session-caps-model"), { target: { value: "small" } });
    fireEvent.change(screen.getByTestId("session-caps-hard-limit"), { target: { value: "9" } });
    fireEvent.click(button());
    await waitFor(() => expect(saved).toBeNull());
    expect(apiClient.put).toHaveBeenCalledWith("/projects/3/session-caps", { caps: [{ amount: 5, on_exhaustion: on }] });
    expect(button()).toBeDisabled();
  });

  it("keeps what happens at each cap apart", async () => {
    const on = { action: "downgrade", model: "small", hard_limit: 9 };
    const own = { amount: 2, autonomy_class: "autonomous", on_exhaustion: on };
    apiClient.get.mockResolvedValue(answer([{ amount: 5 }, own]));
    apiClient.put.mockResolvedValue(answer([{ amount: 5 }, own]));
    renderForm();
    expect(await screen.findByTestId("session-caps-action")).toHaveValue("block");
    expect(screen.getByTestId("session-caps-autonomous-action")).toHaveValue("downgrade");
    expect(screen.getByTestId("session-caps-autonomous-model")).toHaveValue("small");
    expect(screen.queryByTestId("session-caps-model")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-caps")).toHaveTextContent("each acts on its own when it is reached");
    expect(screen.getByTestId("session-caps")).toHaveTextContent("If both are reached at the same amount, requests are refused.");
    expect(button()).toBeDisabled();

    fireEvent.change(screen.getByTestId("session-caps-autonomous-model"), { target: { value: "tiny" } });
    fireEvent.click(button());
    await waitFor(() => expect(saved).toBeNull());
    expect(apiClient.put).toHaveBeenCalledWith("/projects/3/session-caps", {
      caps: [{ amount: 5 }, { ...own, on_exhaustion: { ...on, model: "tiny" } }],
    });

    fireEvent.change(screen.getByTestId("session-caps-autonomous-model"), { target: { value: " " } });
    expect(button()).toBeDisabled();
    type(AUTONOMOUS, "");
    expect(button()).toBeEnabled();
  });
});
