import { beforeAll, describe, expect, it } from "vitest";
import { loadAllLocales } from "@/shared/i18n/testing";
import { ApiError, NetworkError, describeError, toApiError } from "../api/errors";
import { renderStatic } from "../lib/testing";
import { ErrorState, errorText } from "./ErrorState";

beforeAll(loadAllLocales);

const envelope = (status: number, retry?: string) => toApiError(status, { error: { code: "some_code", message: "field name is required" } }, retry);

describe("errorText mapping", () => {
  it("maps each kind to its texts", () => {
    expect(errorText(describeError(envelope(403))).title).toBe("errors.forbidden.title");
    expect(errorText(describeError(envelope(404))).title).toBe("errors.notFound.title");
    expect(errorText(describeError(envelope(500))).title).toBe("errors.server.title");
    expect(errorText(describeError(new NetworkError())).title).toBe("errors.network.title");
    expect(errorText(describeError(envelope(401))).title).toBe("errors.unauthenticated.title");
  });

  it("uses the retry seconds on 429 when known", () => {
    expect(errorText(describeError(envelope(429, "7")))).toMatchObject({ hint: "errors.rateLimited.hint", hintParams: { seconds: 7 } });
    expect(errorText(describeError(envelope(429))).hint).toBe("errors.rateLimited.hintGeneric");
  });

  it("shows the server message only for client errors", () => {
    expect(errorText(describeError(envelope(400))).detail).toBe("field name is required");
    expect(errorText(describeError(envelope(500))).detail).toBeUndefined();
    expect(errorText(describeError(new NetworkError())).code).toBeUndefined();
  });
});

describe("ErrorState", () => {
  it("renders 403 as not available for the role, without retry", () => {
    const html = renderStatic(<ErrorState error={new ApiError(403, "forbidden", "no")} onRetry={() => undefined} />);
    expect(html).toContain("Not available for your role");
    expect(html).toContain('data-error-kind="forbidden"');
    expect(html).not.toContain("Try again</button>");
  });

  it("offers a retry for a server error and shows the code", () => {
    const html = renderStatic(<ErrorState error={envelope(503)} onRetry={() => undefined} />, { locale: "ru" });
    expect(html).toContain("Сервер не смог ответить");
    expect(html).toContain("Код: some_code");
    expect(html).toContain("Повторить");
  });

  it("renders the 429 retry hint", () => {
    expect(renderStatic(<ErrorState error={envelope(429, "30")} />)).toContain("Try again in 30 s.");
  });
});
