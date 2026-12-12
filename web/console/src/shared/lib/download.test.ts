// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MAX_FILE_NAME_LENGTH, REVOKE_AFTER_MS, downloadPath, safeFileName, saveBlob, type DownloadHost } from "./download";

const original = HTMLAnchorElement.prototype.click;
let clicks: Array<{ href: string; download: string; connected: boolean }> = [];

beforeEach(() => {
  clicks = [];
  HTMLAnchorElement.prototype.click = function click(this: HTMLAnchorElement) {
    clicks.push({ href: this.getAttribute("href") ?? "", download: this.download, connected: this.isConnected });
  };
});
afterEach(() => {
  HTMLAnchorElement.prototype.click = original;
  vi.useRealTimers();
});

function fakeHost() {
  const revoked: string[] = [];
  let hide: (() => void) | null = null;
  const host: DownloadHost = {
    document, createObjectURL: () => "blob:fake-1", revokeObjectURL: (url) => revoked.push(url),
    onPageHide: (listener) => { hide = listener; return () => { hide = null; }; },
  };
  return { host, revoked, pageHide: () => hide?.(), subscribed: () => hide !== null };
}

describe("saveBlob", () => {
  it("clicks a temporary link, removes it at once, and revokes the URL after 60 s", () => {
    vi.useFakeTimers();
    const { host, revoked, subscribed } = fakeHost();
    saveBlob(new Blob(["a,b"]), "../audit\u0000.csv", host);
    expect(clicks).toEqual([{ href: "blob:fake-1", download: "audit-.csv", connected: true }]);
    expect(document.querySelectorAll("a").length).toBe(0);
    vi.advanceTimersByTime(REVOKE_AFTER_MS - 1);
    expect(revoked).toEqual([]);
    vi.advanceTimersByTime(1);
    expect(revoked).toEqual(["blob:fake-1"]);
    expect(subscribed()).toBe(false);
  });

  it("revokes once, at pagehide when that comes first", () => {
    vi.useFakeTimers();
    const { host, revoked, pageHide } = fakeHost();
    saveBlob(new Blob(["x"]), "x.json", host);
    pageHide();
    expect(revoked).toEqual(["blob:fake-1"]);
    vi.advanceTimersByTime(REVOKE_AFTER_MS);
    expect(revoked).toEqual(["blob:fake-1"]);
  });
});

describe("downloadPath", () => {
  it("accepts API paths of this origin only", () => {
    downloadPath("/v1/datasets/d1/download?link=x", "d1.zip");
    expect(clicks[0]?.href).toBe("/v1/datasets/d1/download?link=x");
    for (const bad of ["//evil.example.test/v1/x", "/\\evil.example.test/v1/x", "\\\\evil.example.test/v1/x", "https://evil.example.test/v1/x",
      "/v1\\..\\x", "/assets/x.js", "v1/x", "/v1/../login", "javascript:alert(1)"]) {
      expect(() => downloadPath(bad, "x"), bad).toThrow();
    }
    expect(clicks).toHaveLength(1);
  });
});

describe("safeFileName", () => {
  it("drops separators, control and reserved characters and a leading dot", () => {
    expect(safeFileName("a/b\\c:d*e?f\"g<h>i|j")).toBe("a-b-c-d-e-f-g-h-i-j");
    expect(safeFileName(".hidden")).toBe("hidden");
    expect(safeFileName("..")).toBe("download");
    expect(safeFileName("x\u0007y\u009fz")).toBe("x-y-z");
  });

  it("strips bidi controls and other format characters", () => {
    expect(safeFileName("report‮fdp.exe")).toBe("reportfdp.exe");
    expect(safeFileName("a⁦b⁩c​d﻿e‏f g")).toBe("abcdefg");
  });

  it("renames Windows device names, with or without an extension", () => {
    for (const name of ["CON", "prn.txt", "Aux.tar.gz", "nul", "COM1.csv", "lpt9"]) expect(safeFileName(name)).toBe(`_${name}`);
    expect(safeFileName("console.csv")).toBe("console.csv");
    expect(safeFileName("COM10")).toBe("COM10");
  });

  it("ends without dots or spaces and cuts on code points", () => {
    expect(safeFileName("name. . ")).toBe("name");
    const emoji = "\u{1F600}".repeat(MAX_FILE_NAME_LENGTH + 5);
    const cut = safeFileName(emoji);
    expect(Array.from(cut)).toHaveLength(MAX_FILE_NAME_LENGTH);
    expect(cut).toBe("\u{1F600}".repeat(MAX_FILE_NAME_LENGTH));
    expect(safeFileName(`${"a".repeat(MAX_FILE_NAME_LENGTH - 1)}.b`)).toBe("a".repeat(MAX_FILE_NAME_LENGTH - 1));
  });
});
