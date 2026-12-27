import { expectBody, type ApiClient } from "@/shared/api";
import { InvalidRecordError, toItems } from "./parse";

/** A project the caller can read, as far as record pages need it. */
export interface ProjectRef {
  id: string;
  name: string;
}

/** Without a limit the directory contains every project this caller may read. */
export async function listProjects(api: ApiClient, signal?: AbortSignal): Promise<ProjectRef[]> {
  return (await projectDirectory(api, signal)).items;
}

export async function projectDirectory(api: ApiClient, signal?: AbortSignal): Promise<{ items: ProjectRef[]; total: number | null }> {
  const body = await expectBody(api.GET("/v1/projects", { signal }));
  const items = toItems(body, "project list").map((item) => {
    if (item === null || typeof item !== "object") throw new InvalidRecordError("project");
    const raw = item as Record<string, unknown>;
    const id = typeof raw.id === "string" ? raw.id : "";
    if (!id) throw new InvalidRecordError("project");
    return { id, name: typeof raw.name === "string" && raw.name ? raw.name : id };
  });
  const total = body && typeof body === "object" && "total" in body ? body.total : null;
  return { items, total: typeof total === "number" && Number.isSafeInteger(total) && total >= items.length ? total : null };
}
