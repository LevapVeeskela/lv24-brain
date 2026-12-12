import { describe, expect, it } from "vitest";
import { ApiError } from "./errors";
import { expectData, expectNoContent } from "./expectData";

const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

describe("expectData", () => {
  it("returns the data of a success with a body", async () => {
    await expect(expectData(Promise.resolve({ data: { id: "m1" }, response: json(200, { id: "m1" }) }))).resolves.toEqual({ id: "m1" });
  });

  it("throws the ApiError with the envelope and Retry-After for a failure", async () => {
    const response = new Response(null, { status: 429, headers: { "Retry-After": "30" } });
    const failure = await expectData(Promise.resolve({ error: { error: { code: "rate_limited", message: "slow down" } }, response })).catch((caught: unknown) => caught);
    expect(failure).toBeInstanceOf(ApiError);
    expect(failure).toMatchObject({ status: 429, code: "rate_limited", retryAfterSeconds: 30 });
  });

  it("never casts a 204 to data", async () => {
    const failure = await expectData(Promise.resolve({ data: undefined, response: new Response(null, { status: 204 }) })).catch((caught: unknown) => caught);
    expect(failure).toMatchObject({ status: 204, code: "empty_response" });
  });
});

describe("expectNoContent", () => {
  it("resolves for a 204 and throws the ApiError for a failure", async () => {
    await expect(expectNoContent(Promise.resolve({ response: new Response(null, { status: 204 }) }))).resolves.toBeUndefined();
    await expect(expectNoContent(Promise.resolve({ error: undefined, response: new Response(null, { status: 403 }) }))).rejects.toMatchObject({ status: 403 });
  });
});
