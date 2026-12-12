let available = false;

/**
 * Whether this browser can create a WebGL2 context (sigma 4 needs it). Only
 * a success is cached (the probe's context is freed at once); a failure is
 * probed again on the next call ("Try again"), since a browser can get its
 * GPU back. Callers run it in an effect, never during render.
 */
export function webglAvailable(): boolean {
  if (!available) available = probeWebgl();
  return available;
}

function probeWebgl(): boolean {
  // Checked first, so environments without WebGL at all (server rendering, jsdom) never call getContext.
  if (typeof document === "undefined" || typeof WebGL2RenderingContext === "undefined") return false;
  try {
    const context = document.createElement("canvas").getContext("webgl2");
    if (!context) return false;
    // Free the probe's context at once: browsers limit live contexts per page.
    context.getExtension("WEBGL_lose_context")?.loseContext();
    return true;
  } catch {
    return false;
  }
}
