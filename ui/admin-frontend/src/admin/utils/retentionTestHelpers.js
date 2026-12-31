import { act, screen, waitFor } from "@testing-library/react";

/** Answers /retention-removed with removed, and all else as the mock did before. */
export const mockRemoved = (apiClient, removed) => {
  const get = apiClient.get.getMockImplementation();
  apiClient.get.mockImplementation((url, config) => (url === "/retention-removed" ? Promise.resolve({ data: { data: removed } }) : get(url, config)));
};

/** Checks that the page has asked and shows no notice. */
export const expectNoRemovedNotice = async (apiClient) => {
  await waitFor(() => expect(apiClient.get.mock.calls.map(([url]) => url)).toContain("/retention-removed"));
  await act(async () => {});
  expect(screen.queryByText(/removed by retention/)).not.toBeInTheDocument();
};
