import { describe, expect, it } from "vitest";
import { buildModel, groupNeighbours, MAX_NODE_SIZE, MIN_NODE_SIZE, neighbourhood, neighboursOf, searchNodes, visibleNodes } from "./graphModel";
import { InvalidGraphError, parseGraph } from "./parse";
import { dateProblems, EMPTY_QUERY, localDay, paramsFromQuery, queryFromParams, serverKey, sinceInstant, untilInstant } from "./query";
import { SAMPLE } from "../testing/fakes";
import { graphEn } from "@/shared/i18n/messages/parts/graph";
import { graphRu } from "@/shared/i18n/messages/parts/ru/graph";
import { graphZh } from "@/shared/i18n/messages/parts/zh/graph";
import { selectPlural } from "@/shared/i18n";

const sample = () => buildModel(parseGraph(JSON.stringify(SAMPLE)));
const indexOf = (id: string) => {
  const node = sample().byId.get(id);
  if (!node) throw new Error(`no ${id}`);
  return node.index;
};

describe("parseGraph", () => {
  it("keeps the raw text, drops dangling edges and defaults the status", () => {
    const raw = JSON.stringify({ ...SAMPLE, edges: [...SAMPLE.edges, { from: "d1", to: "n1", type: "relates_to" }] });
    const data = parseGraph(raw);
    expect(data.raw).toBe(raw);
    expect(data.nodes).toHaveLength(7);
    expect(data.edges.map((edge) => `${edge.from}>${edge.to}:${edge.status}`)).toContain("d1>n1:accepted");
    expect(data.edges.some((edge) => edge.to === "missing")).toBe(false);
    expect(data.stats.totalNodes).toBe(7);
  });

  it("drops duplicate nodes and refuses a body without node arrays or ids", () => {
    const twice = parseGraph(JSON.stringify({ nodes: [SAMPLE.nodes[1], SAMPLE.nodes[1]], edges: [], truncated: false, stats: {} }));
    expect(twice.nodes).toHaveLength(1);
    expect(twice.stats.nodes).toBe(1);
    expect(() => parseGraph("{\"nodes\":{}}")).toThrow(InvalidGraphError);
    expect(() => parseGraph(JSON.stringify({ nodes: [{ kind: "note" }], edges: [] }))).toThrow(InvalidGraphError);
    expect(() => parseGraph("not json")).toThrow(InvalidGraphError);
  });
});

describe("buildModel", () => {
  it("counts degrees, sizes nodes by degree and flags pending and superseded", () => {
    const model = sample();
    const d1 = model.byId.get("d1");
    const d0 = model.byId.get("d0");
    expect(d1?.degree).toBe(3);
    expect(model.byId.get("x1")?.degree).toBe(0);
    expect(model.byId.get("x1")?.size).toBe(MIN_NODE_SIZE);
    expect(d1 && d0 && d1.size > d0.size).toBe(true);
    expect(d0?.superseded).toBe(true);
    expect(d1?.superseded).toBe(false);
    expect(model.edges.filter((edge) => edge.pending).map((edge) => edge.type)).toEqual(["evidences"]);
    expect(model.edges).toHaveLength(4);
  });

  it("tolerates unknown kinds and collects projects and kinds", () => {
    const model = sample();
    expect(model.kinds).toEqual(["project", "decision", "note", "tag", "comet"]);
    expect(model.projects).toEqual(["apollo", "borealis"]);
  });

  it("caps the node size", () => {
    const hub = { id: "hub", kind: "note", label: "hub", weight: 0 };
    const leaves = Array.from({ length: 400 }, (_, index) => ({ id: `l${index}`, kind: "note", label: `l${index}`, weight: 0 }));
    const model = buildModel(parseGraph(JSON.stringify({
      nodes: [hub, ...leaves], edges: leaves.map((leaf) => ({ from: "hub", to: leaf.id, type: "links", status: "accepted" })),
      truncated: false, stats: {},
    })));
    expect(model.byId.get("hub")?.size).toBe(MAX_NODE_SIZE);
  });
});

describe("neighbours", () => {
  it("lists relations with their direction and groups them by type", () => {
    const model = sample();
    const d1 = model.byId.get("d1");
    if (!d1) throw new Error("no d1");
    const groups = groupNeighbours(neighboursOf(model, d1));
    expect(groups.map((group) => group.key)).toEqual(["in:evidences", "out:in_project", "out:supersedes"]);
    expect(groups[0]?.items[0]?.node.id).toBe("n1");
  });

  it("walks one to three hops in both directions", () => {
    const model = sample();
    const ids = (depth: number) => [...neighbourhood(model, indexOf("d0"), depth)].map((index) => model.nodes[index]?.id).sort();
    expect(ids(1)).toEqual(["d0", "d1"]);
    expect(ids(2)).toEqual(["d0", "d1", "n1", "project:apollo"]);
    expect(ids(3)).toEqual(["d0", "d1", "n1", "project:apollo", "tag:perf"]);
  });
});

describe("visual filters", () => {
  it("keeps a project's nodes and the project-less nodes next to them", () => {
    const model = sample();
    const ids = [...visibleNodes(model, { project: "apollo", focus: null })].map((index) => model.nodes[index]?.id).sort();
    expect(ids).toEqual(["d0", "d1", "n1", "project:apollo", "tag:perf"]);
  });

  it("combines the project filter with the neighbour depth of the selection", () => {
    const model = sample();
    const ids = [...visibleNodes(model, { project: "apollo", focus: { index: indexOf("d0"), depth: 1 } })].map((index) => model.nodes[index]?.id).sort();
    expect(ids).toEqual(["d0", "d1"]);
  });

  it("searches labels and ids, case- and accent-insensitive, exact label first", () => {
    const model = sample();
    expect(searchNodes(model, "elan").map((node) => node.id)).toEqual(["n2"]);
    expect(searchNodes(model, "USE").map((node) => node.id)).toEqual(["d1", "d0"]);
    expect(searchNodes(model, "perf").map((node) => node.id)).toEqual(["tag:perf"]);
    expect(searchNodes(model, "  ")).toEqual([]);
    expect(searchNodes(model, "use", new Set([indexOf("d0")])).map((node) => node.id)).toEqual(["d0"]);
  });
});

describe("URL query", () => {
  it("round-trips every filter and omits the defaults", () => {
    const query = { kinds: ["note", "decision"], project: "apollo", since: "2026-11-01", until: "2026-12-01", q: "sigma", depth: 2, scope: "user:u-9" };
    const params = paramsFromQuery(query);
    expect(queryFromParams(new URLSearchParams(params.toString()))).toEqual(query);
    expect(paramsFromQuery(EMPTY_QUERY).toString()).toBe("");
  });

  it("drops malformed values instead of sending them; an impossible day is kept to be explained", () => {
    const query = queryFromParams(new URLSearchParams("kinds=note,DROP%20TABLE,,tag&since=2026-13-45&until=yesterday&depth=9&scope=everyone"));
    expect(query).toEqual({ ...EMPTY_QUERY, kinds: ["note", "tag"], since: "2026-13-45" });
    expect(dateProblems(query.since, query.until)).toEqual({ since: "invalid", until: null });
    expect(sinceInstant(query.since)).toBeUndefined();
  });

  it("knows calendar days and inverted ranges", () => {
    expect(localDay("2028-02-29")?.getDate()).toBe(29);
    expect(localDay("2026-02-29")).toBeNull();
    expect(localDay("2026-04-31")).toBeNull();
    expect(dateProblems("2026-12-10", "2026-12-01")).toEqual({ since: null, until: "inverted" });
    expect(dateProblems("2026-12-01", "2026-12-01")).toEqual({ since: null, until: null });
    expect(dateProblems("2026-02-30", "2026-01-01")).toEqual({ since: "invalid", until: null });
  });

  it("keys server filters only and sends whole days as RFC 3339 instants", () => {
    const base = { ...EMPTY_QUERY, kinds: ["note", "tag"] };
    expect(serverKey({ ...base, q: "x", project: "p", depth: 3 })).toBe(serverKey(base));
    expect(serverKey({ ...base, kinds: ["tag", "note"] })).toBe(serverKey(base));
    expect(serverKey({ ...base, since: "2026-01-01" })).not.toBe(serverKey(base));
    // Local days: the start and the end of that day in the browser's time zone, as UTC instants.
    expect(sinceInstant("2026-12-01")).toBe(new Date(2026, 11, 1).toISOString());
    expect(untilInstant("2026-12-01")).toBe(new Date(2026, 11, 1, 23, 59, 59, 999).toISOString());
    expect(Date.parse(untilInstant("2026-12-01") ?? "") - Date.parse(sinceInstant("2026-12-01") ?? "")).toBe(86_399_999);
    expect(sinceInstant("")).toBeUndefined();
  });
});

describe("graph messages", () => {
  it("gives every plural branch but exact ones a number (21 is `one` in Russian)", () => {
    for (const messages of [graphEn, graphRu, graphZh]) {
      for (const [key, text] of Object.entries(messages)) {
        for (const match of text.matchAll(/(?:^|\s)(one|few|many|other) \{([^{}]*)\}/g)) {
          expect(match[2], `${key} ${match[1]}`).toContain("#");
        }
      }
    }
    expect(selectPlural("ru", graphRu["graph.list.top"], { count: 1 })).toMatch(/^Самый связанный узел\./);
    expect(selectPlural("ru", graphRu["graph.list.top"], { count: 21 })).toMatch(/^21 самый связанный узел\./);
    expect(selectPlural("ru", graphRu["graph.list.top"], { count: 25 })).toMatch(/^25 самых связанных узлов\./);
  });
});
