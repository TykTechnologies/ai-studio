import React from "react";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import "@testing-library/jest-dom";
import { AxiosError } from "axios";
import { ThemeProvider } from "@mui/material/styles";
import { MemoryRouter, Routes, Route } from "react-router-dom";
import testTheme from "../../utils/testTheme";
import AgentDetail from "./AgentDetail";
import apiClient from "../../utils/apiClient";
import { fetchCSRFToken } from "../../utils/urlUtils";
import { csrfTokenHeader } from "../../../runtimeConfig";
import { PermissionsProvider } from "../../context/PermissionsContext";
import { clearIdentity } from "../../utils/identityStore";
import agentResponse from "./__fixtures__/agentResponse.json";

// The managed agent page against the real API client: only the network is
// replaced (TAS-140, TAS-142, TAS-143). The fixture is a response of
// GET /api/v1/agents/:id.

jest.mock("../../utils/urlUtils", () => ({
  ...jest.requireActual("../../utils/urlUtils"),
  fetchCSRFToken: jest.fn(),
}));

class FakeEventSource extends EventTarget {
  constructor(url) {
    super();
    this.url = url;
    this.close = jest.fn();
    FakeEventSource.last = this;
  }

  // An event the server sent; without data, the browser's own error event.
  // Listener exceptions surface as window errors, as in a browser.
  emit(type, data) {
    const event = data === undefined ? new Event(type) : new MessageEvent(type, { data: JSON.stringify(data) });
    act(() => {
      this.dispatchEvent(event);
      if (type === "error" && this.onerror) this.onerror(event);
    });
  }
}

const admin = { id: "1", attributes: { is_admin: true, has_admin_access: true, permissions: ["*"] } };

let requests;
let replies; // "method url-prefix" -> { status, data }
const originalAdapter = apiClient.defaults.adapter;
const originalEventSource = global.EventSource;
const windowErrors = [];
const onWindowError = (event) => {
  windowErrors.push(event.message);
  event.preventDefault();
};

beforeAll(() => {
  window.HTMLElement.prototype.scrollIntoView = jest.fn();
  window.addEventListener("error", onWindowError);
});

afterAll(() => {
  window.removeEventListener("error", onWindowError);
});

beforeEach(() => {
  clearIdentity();
  fetchCSRFToken.mockResolvedValue("csrf-token");
  requests = [];
  windowErrors.length = 0;
  replies = { get: { status: 200, data: agentResponse }, post: { status: 200, data: {} }, delete: { status: 200, data: {} } };
  global.EventSource = FakeEventSource;
  // The old page sent with fetch; it must not be used any more.
  global.fetch = jest.fn(async () => ({ ok: true, json: async () => ({}) }));
  apiClient.defaults.adapter = async (config) => {
    requests.push(config);
    const reply = { statusText: "", headers: {}, config, ...replies[config.method] };
    if (reply.status >= 400) {
      throw new AxiosError(`Request failed with status code ${reply.status}`, "ERR", config, {}, reply);
    }
    return reply;
  };
  jest.spyOn(console, "error").mockImplementation(() => {});
  jest.spyOn(console, "log").mockImplementation(() => {});
});

afterEach(() => {
  apiClient.defaults.adapter = originalAdapter;
  global.EventSource = originalEventSource;
  delete global.fetch;
  console.error.mockRestore();
  console.log.mockRestore();
});

const renderDetail = async () => {
  render(
    <ThemeProvider theme={testTheme}>
      <MemoryRouter initialEntries={["/admin/agents/1"]}>
        <PermissionsProvider identity={admin}>
          <Routes>
            <Route path="/admin/agents/:id" element={<AgentDetail />} />
            <Route path="/admin/agents" element={<div>agent list</div>} />
          </Routes>
        </PermissionsProvider>
      </MemoryRouter>
    </ThemeProvider>,
  );
  await screen.findByText("Test Interface");
};

const connect = async () => {
  await renderDetail();
  fireEvent.click(within(screen.getByText("Test Interface").parentElement).getByRole("button"));
  await waitFor(() => expect(FakeEventSource.last?.url).toContain("/agents/1/stream"));
  FakeEventSource.last.emit("session", { session_id: "s-1" });
  await screen.findByText(/Connected to the managed agent/);
};

const send = (text) => {
  fireEvent.change(screen.getByPlaceholderText("Type a message..."), { target: { value: text } });
  fireEvent.click(screen.getByRole("button", { name: "Send" }));
};

describe("AgentDetail test interface (TAS-140)", () => {
  beforeEach(() => {
    FakeEventSource.last = undefined;
  });

  it("sends the message with the CSRF token and shows the reply", async () => {
    await connect();
    send("Hello agent");
    await waitFor(() => expect(requests.some((r) => r.method === "post")).toBe(true));
    const post = requests.find((r) => r.method === "post");
    expect(post.url).toBe("/agents/1/message?session_id=s-1");
    expect(post.headers[csrfTokenHeader()]).toBe("csrf-token");
    expect(JSON.parse(post.data)).toEqual({ message: "Hello agent", history: [] });
    expect(global.fetch).not.toHaveBeenCalled();

    FakeEventSource.last.emit("content", { content: "Hello human", is_final: true });
    expect(await screen.findByText("Hello human")).toBeInTheDocument();
  });

  it("shows a plain-text 403 as it is and lets the user try again", async () => {
    replies.post = { status: 403, data: "Forbidden - CSRF token not found in request\n" };
    await connect();
    send("Hello agent");
    expect(await screen.findByText("Forbidden - CSRF token not found in request")).toBeInTheDocument();
    expect(screen.queryByText(/not valid JSON/)).not.toBeInTheDocument();
    expect(screen.getByPlaceholderText("Type a message...")).toBeEnabled();
  });

  it("reports a lost connection once and throws nothing", async () => {
    await connect();
    send("Hello agent");
    await waitFor(() => expect(requests.some((r) => r.method === "post")).toBe(true));
    FakeEventSource.last.emit("error");
    expect(screen.getAllByText(/Connection lost/)).toHaveLength(1);
    expect(windowErrors).toEqual([]);
    expect(screen.getByPlaceholderText("Type a message...")).toBeEnabled();
  });

  it("shows an error the agent sent, without reporting a lost connection", async () => {
    await connect();
    FakeEventSource.last.emit("error", { type: "ERROR", content: "the agent failed" });
    expect(await screen.findByText("the agent failed")).toBeInTheDocument();
    expect(screen.queryByText(/Connection lost/)).not.toBeInTheDocument();
  });
});

describe("AgentDetail delete dialog (TAS-142)", () => {
  const openDialog = async () => {
    await renderDetail();
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    return screen.findByRole("dialog");
  };

  it("has a Delete button that deletes and returns to the list", async () => {
    const dialog = await openDialog();
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await screen.findByText("agent list")).toBeInTheDocument();
    expect(requests.some((r) => r.method === "delete" && r.url === "/agents/1")).toBe(true);
  });

  it("shows a failed delete in the dialog, and not again when reopened", async () => {
    replies.delete = { status: 500, data: { errors: [{ detail: "database is away" }] } };
    const dialog = await openDialog();
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await within(dialog).findByText("database is away")).toBeInTheDocument();

    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(screen.queryByText("database is away")).not.toBeInTheDocument();
  });
});

describe("AgentDetail overview (TAS-143)", () => {
  it("shows the creation date and the App's resources", async () => {
    await renderDetail();
    expect(screen.getByText(new Date(agentResponse.data.created_at).toLocaleString())).toBeInTheDocument();
    expect(screen.getByText("Model providers (1)")).toBeInTheDocument();
    expect(screen.getByText("gpt")).toBeInTheDocument();
    expect(screen.getByText("openai")).toBeInTheDocument();
    expect(screen.getByText("Tools (1)")).toBeInTheDocument();
    expect(screen.getByText("Weather")).toBeInTheDocument();
    expect(screen.getByText("Datasources (1)")).toBeInTheDocument();
    expect(screen.getByText("Manual")).toBeInTheDocument();
  });

  it.each([undefined, null, "", "not a date"])("shows a dash for the date %p", async (created_at) => {
    replies.get = { status: 200, data: { data: { ...agentResponse.data, created_at } } };
    await renderDetail();
    expect(screen.queryByText("Invalid Date")).not.toBeInTheDocument();
    expect(screen.getByText("Created").parentElement).toHaveTextContent(/^Created–$/);
  });
});
