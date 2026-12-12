import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidRecordError, toItems } from "./parse";

/** A project the caller can read, as far as record pages need it. */
export interface ProjectRef {
  id: string;
  name: string;
}

/** `GET /v1/projects`: the projects the caller can read (the API pages nothing here). */
export async function listProjects(api: ApiClient, signal?: AbortSignal): Promise<ProjectRef[]> {
  const items = toItems(await expectBody(api.GET("/v1/projects", { signal })), "project list");
  return items.map((item) => {
    if (item === null || typeof item !== "object") throw new InvalidRecordError("project");
    const raw = item as Record<string, unknown>;
    const id = typeof raw.id === "string" ? raw.id : "";
    if (!id) throw new InvalidRecordError("project");
    return { id, name: typeof raw.name === "string" && raw.name ? raw.name : id };
  });
}
