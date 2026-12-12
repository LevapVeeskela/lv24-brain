interface FocusTargetLike {
  isConnected?: boolean;
  focus?: () => void;
}

/** Returns focus to the trigger unless it left the document. */
export function restoreFocusIfConnected(target: FocusTargetLike | null): void {
  if (target?.isConnected && typeof target.focus === "function") target.focus();
}
