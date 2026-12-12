import { describe, expect, it } from "vitest";
import { toProjectSummary } from "@/entities/project";
import { filterProjects, projectFiltersFromQuery } from "./filters";

const project = (id: string, name: string, restricted = false) => toProjectSummary({ id, name, restricted });

describe("project filters", () => {
  it("search folds case and accents (Latin, Cyrillic, Turkish) over the name and the id", () => {
    const projects = [project("cafe", "Café Tools"), project("zvezda", "Звёзды"), project("izmir", "İzmir port", true)];
    const ids = (q: string, access: "" | "restricted" | "open" = "") => filterProjects(projects, { q, access }).map((item) => item.id);
    expect(ids("CAFE")).toEqual(["cafe"]);
    expect(ids("café")).toEqual(["cafe"]);
    expect(ids("звезды")).toEqual(["zvezda"]);
    expect(ids("ızmır")).toEqual(["izmir"]);
    expect(ids("", "restricted")).toEqual(["izmir"]);
    expect(ids("zv", "open")).toEqual(["zvezda"]);
  });

  it("drops an unknown access value from the address", () => {
    expect(projectFiltersFromQuery(new URLSearchParams("access=secret&q=x"))).toEqual({ q: "x", access: "" });
  });
});
