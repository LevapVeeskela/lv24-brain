import type { MessageKey } from "@/shared/i18n";
import type { BadgeTone } from "@/shared/ui";
import { VISIBILITIES, type KnowledgeRecord, type RecordViewer, type Visibility } from "../model/types";

export interface VisibilityMeta {
  labelKey: MessageKey;
  /** Who can read a record with this visibility, in one sentence. */
  meaningKey: MessageKey;
  tone: BadgeTone;
}

export const VISIBILITY_META: Readonly<Record<Visibility, VisibilityMeta>> = {
  private: { labelKey: "record.visibility.private", meaningKey: "record.visibility.privateMeaning", tone: "warning" },
  project: { labelKey: "record.visibility.project", meaningKey: "record.visibility.projectMeaning", tone: "info" },
  org: { labelKey: "record.visibility.org", meaningKey: "record.visibility.orgMeaning", tone: "neutral" },
};

const has = (viewer: RecordViewer, capability: RecordViewer["capabilities"][number]) => viewer.capabilities.includes(capability);

/** The record belongs to the viewer. */
export function isOwnRecord(record: KnowledgeRecord, viewer: RecordViewer): boolean {
  return record.createdBy !== "" && record.createdBy === viewer.id;
}

/**
 * Visibilities the viewer may give a record, mirroring the server's rule
 * (handlers_visibility.go): project managers up to org, writers up to
 * project, private only with records.read_own_private and only for a record
 * that has an owner (the server refuses private for an ownerless record).
 * Only a hint for the form: the server decides and answers 403 otherwise.
 */
export function givableVisibilities(viewer: RecordViewer, record?: Pick<KnowledgeRecord, "createdBy">): Visibility[] {
  const ownerless = record !== undefined && record.createdBy === "";
  const widest: Visibility | null = has(viewer, "projects.manage") ? "org" : has(viewer, "records.write") ? "project" : null;
  if (widest === null) return [];
  const limit = VISIBILITIES.indexOf(widest);
  return VISIBILITIES.filter((value, index) => index <= limit && (value !== "private" || (!ownerless && has(viewer, "records.read_own_private"))));
}

/** The viewer may try to change this record's visibility: an owner with records.share_own, or a project manager. */
export function canShare(record: KnowledgeRecord, viewer: RecordViewer): boolean {
  if (has(viewer, "projects.manage")) return true;
  return isOwnRecord(record, viewer) && has(viewer, "records.share_own");
}

/** Reading this record is an admin read of another user's private data: audited, visible to the owner. */
export function isAuditedRead(record: KnowledgeRecord, viewer: RecordViewer): boolean {
  return record.visibility === "private" && record.createdBy !== "" && !isOwnRecord(record, viewer);
}

/** Whether a change narrows who can read (true) or widens it (false). */
export function narrows(from: Visibility, to: Visibility): boolean {
  return VISIBILITIES.indexOf(to) < VISIBILITIES.indexOf(from);
}
