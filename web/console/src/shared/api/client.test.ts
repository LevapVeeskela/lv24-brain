import { describe, expect, it } from "vitest";
import { createApiClient, networkAwareFetch } from "./client";
import { NetworkError } from "./errors";

const request = () => new Request("http://console.example.test/v1/auth/me");

describe("networkAwareFetch", () => {
  it("wraps a failed fetch into NetworkError with the cause", async () => {
    const cause = new TypeError("Failed to fetch");
    const wrapped = networkAwareFetch(() => Promise.reject(cause));
    const error = await wrapped(request()).catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(NetworkError);
    expect((error as NetworkError).cause).toBe(cause);
  });

  it("keeps an abort as AbortError", async () => {
    const abort = new DOMException("aborted", "AbortError");
    await expect(networkAwareFetch(() => Promise.reject(abort))(request())).rejects.toBe(abort);
  });

  it("passes an HTTP answer through, including error statuses", async () => {
    const response = new Response("{}", { status: 503 });
    await expect(networkAwareFetch(() => Promise.resolve(response))(request())).resolves.toBe(response);
  });

  it("is what the API client uses", async () => {
    const client = createApiClient({ baseUrl: "http://console.example.test", fetch: () => Promise.reject(new TypeError("offline")) });
    await expect(client.GET("/v1/auth/me")).rejects.toBeInstanceOf(NetworkError);
  });
});
