import type { TakeawayAction, TakeawayStatus } from "../model/types";

const TARGET: Readonly<Record<TakeawayAction, TakeawayStatus>> = { accept: "accepted", reject: "rejected", retire: "retired" };

/** The status an action moves a takeaway to. */
export const statusAfter = (action: TakeawayAction): TakeawayStatus => TARGET[action];

/**
 * The status changes the server allows from a state (domain.CanTransitionTo):
 * proposed → accepted or rejected, accepted → retired; rejected and retired
 * are final (kept as labels, never reopened).
 */
export function actionsFor(status: TakeawayStatus): readonly TakeawayAction[] {
  switch (status) {
    case "proposed": return ["accept", "reject"];
    case "accepted": return ["retire"];
    default: return [];
  }
}

/** Votes go to live lessons only: a rejected or retired takeaway is a closed label. */
export const takesFeedback = (status: TakeawayStatus): boolean => status === "proposed" || status === "accepted";

/**
 * Whether the console offers to edit the text. The server lets the owner
 * change the text in any state; the console offers it while the takeaway
 * is proposed, before it is accepted into agents' context (an accepted
 * lesson is retired and replaced, not rewritten under its readers).
 */
export const editsText = (status: TakeawayStatus): boolean => status === "proposed";
