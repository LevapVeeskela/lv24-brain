// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { ApiProvider, useApi } from "./ApiContext";
import { createApiClient } from "./client";

function Probe() {
  const api = useApi();
  return <span data-testid="probe">{typeof api.GET}</span>;
}

describe("ApiProvider / useApi", () => {
  it("hands the provided client to the page", () => {
    render(<ApiProvider client={createApiClient({ baseUrl: "http://console.example.test" })}><Probe /></ApiProvider>);
    expect(screen.getByTestId("probe").textContent).toBe("function");
  });

  it("fails loudly without a provider", () => {
    expect(() => render(<Probe />)).toThrow("ApiProvider is required");
  });
});
