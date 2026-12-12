import { useCallback } from "react";
import type { NodeShape } from "../lib/kinds";

/**
 * The shape of a node kind, coloured by its token. The colour is set through
 * the CSSOM (`style.setProperty`), which the CSP allows; a style attribute
 * would be blocked.
 */
export function NodeShapeIcon({ shape, colorToken }: { shape: NodeShape; colorToken: `--${string}` }) {
  const paint = useCallback((element: SVGSVGElement | null) => {
    element?.style.setProperty("color", `var(${colorToken})`);
  }, [colorToken]);
  return (
    <svg ref={paint} className="graph-shape" viewBox="0 0 12 12" width="12" height="12" aria-hidden="true" focusable="false">
      {shape === "circle" && <circle cx="6" cy="6" r="5" fill="currentColor" />}
      {shape === "square" && <rect x="1" y="1" width="10" height="10" rx="1.5" fill="currentColor" />}
      {shape === "diamond" && <path d="M6 0.5 11.5 6 6 11.5 0.5 6Z" fill="currentColor" />}
      {shape === "triangle" && <path d="M6 1 11.5 11H0.5Z" fill="currentColor" />}
      {shape === "bar" && <rect x="0.5" y="3.5" width="11" height="5" rx="1" fill="currentColor" />}
    </svg>
  );
}
