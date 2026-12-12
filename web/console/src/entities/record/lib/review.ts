import type { RecordProvenance } from "../model/types";

/**
 * The review state of a record, as the engine decides it
 * (`domain.Provenance.Quarantined` / `NeedsReview`):
 * - `reviewed`: a person wrote it (an empty origin predates provenance and
 *   counts as a person), or an agent, connector or import write was reviewed;
 * - `unreviewed`: an agent, connector or import write nobody reviewed yet,
 *   cleared by `brain record review`;
 * - `unknownOrigin`: an origin this engine does not know; review does not
 *   clear it, the file needs a hand edit.
 * The last two are quarantined: lists, search and agents' context leave them
 * out, the single read still returns them.
 */
export type RecordReview = "reviewed" | "unreviewed" | "unknownOrigin";

const NON_HUMAN_ORIGINS: ReadonlySet<string> = new Set(["agent", "connector", "import"]);

export function recordReview(provenance: Pick<RecordProvenance, "origin" | "reviewed">): RecordReview {
  const { origin, reviewed } = provenance;
  if (origin === "" || origin === "human") return "reviewed";
  if (!NON_HUMAN_ORIGINS.has(origin)) return "unknownOrigin";
  return reviewed ? "reviewed" : "unreviewed";
}
