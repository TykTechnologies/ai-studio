import React from "react";
import { render, screen, waitFor } from "@testing-library/react";
import "@testing-library/jest-dom";
import pubClient from "../../utils/pubClient";
import {
  ManagedBadge,
  ExternalIdField,
  ManagedEditBanner,
  lockRowActions,
  lockBulkActions,
  managedByOf,
  useManagedReadOnly,
  withoutExternalRef,
} from "./ExternallyManaged";

jest.mock("../../utils/pubClient", () => ({ __esModule: true, default: { get: jest.fn() } }));
jest.mock("../../../components/common/Icon", () => () => null);

const managed = { id: "1", attributes: { name: "a", managed_by: "tyk-operator" } };
const plain = { id: "2", attributes: { name: "b", managed_by: "" } };
const isLocked = (item) => managedByOf(item) !== "";

beforeEach(() => {
  jest.clearAllMocks();
  localStorage.clear();
});

describe("ExternallyManaged pieces", () => {
  it("render nothing for an unmanaged object", () => {
    const { container } = render(
      <>
        <ManagedBadge managedBy="" />
        <ExternalIdField externalId="" />
        <ManagedEditBanner managedBy="" />
      </>,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("withoutExternalRef drops the three fields and keeps the rest", () => {
    expect(withoutExternalRef({ name: "n", external_id: "x", managed_by: "m", resource_version: "1" })).toEqual({ name: "n" });
  });

  it("lockRowActions disables only the mutating actions on locked rows", () => {
    const [edit, clone, own] = lockRowActions(
      [
        { key: "edit", label: "Edit" },
        { key: "clone", label: "Clone" },
        { key: "delete", label: "Delete", disabled: () => true, disabledReason: "own" },
      ],
      isLocked,
    );
    expect(edit.disabled(managed)).toBe(true);
    expect(edit.disabledReason(managed)).toMatch(/Managed by tyk-operator/);
    expect(edit.disabled(plain)).toBe(false);
    expect(clone.disabled).toBeUndefined();
    expect(own.disabled(plain)).toBe(true);
    expect(own.disabledReason(plain)).toBe("own");
  });

  it("lockBulkActions disables every action while a locked row is selected", () => {
    const [del] = lockBulkActions([{ key: "delete", label: "Delete" }], isLocked);
    expect(del.disabled([plain])).toBe(false);
    expect(del.disabled([plain, managed])).toBe(true);
    expect(del.disabledReason([managed])).toMatch(/tyk-operator/);
  });
});

const Probe = ({ enabled }) => <span data-testid="ro">{String(useManagedReadOnly(enabled))}</span>;

describe("useManagedReadOnly", () => {
  it("does not ask for the config when no managed object is shown", () => {
    render(<Probe enabled={false} />);
    expect(screen.getByTestId("ro")).toHaveTextContent("false");
    expect(pubClient.get).not.toHaveBeenCalled();
  });

  it("follows externallyManagedReadOnly from /auth/config", async () => {
    pubClient.get.mockResolvedValue({ data: { externallyManagedReadOnly: true } });
    render(<Probe enabled />);
    await waitFor(() => expect(screen.getByTestId("ro")).toHaveTextContent("true"));
    expect(pubClient.get).toHaveBeenCalledWith("/auth/config");
  });

  it("stays in warn mode when the config cannot be read", async () => {
    pubClient.get.mockRejectedValue(new Error("offline"));
    render(<Probe enabled />);
    await waitFor(() => expect(pubClient.get).toHaveBeenCalled());
    expect(screen.getByTestId("ro")).toHaveTextContent("false");
  });
});
