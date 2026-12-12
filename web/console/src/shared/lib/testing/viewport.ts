/**
 * Test double for `window.matchMedia` at a given viewport width (no real
 * layout). Supports `(min-width: Npx)` and `(max-width: Npx)` and their `and`
 * combinations; other features evaluate to false. Test-only module.
 */
export function evaluateMediaQuery(query: string, width: number): boolean {
  const parts = query.split(/\band\b/).map((part) => part.trim()).filter(Boolean);
  if (parts.length === 0) return false;
  return parts.every((part) => {
    const match = /^\((min|max)-width:\s*(\d+)px\)$/.exec(part);
    if (!match) return false;
    const limit = Number(match[2]);
    return match[1] === "min" ? width >= limit : width <= limit;
  });
}

interface WindowLike {
  matchMedia: (query: string) => {
    matches: boolean;
    media: string;
    addEventListener: () => void;
    removeEventListener: () => void;
  };
}

/** Runs `fn` with a global `window` whose matchMedia answers for `width`. */
export function withViewport<T>(width: number, fn: () => T): T {
  const scope = globalThis as unknown as { window?: WindowLike };
  const previous = scope.window;
  scope.window = {
    matchMedia: (query) => ({
      matches: evaluateMediaQuery(query, width),
      media: query,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
    }),
  };
  try {
    return fn();
  } finally {
    if (previous === undefined) delete scope.window;
    else scope.window = previous;
  }
}

export const VIEWPORTS = { phone: 375, tablet: 768, desktop: 1280 } as const;
