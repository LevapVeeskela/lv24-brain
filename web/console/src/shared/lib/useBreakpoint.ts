import { MEDIA, type Breakpoint } from "../config/breakpoints";
import { useMediaQuery } from "./useMediaQuery";

/** phone < 768 px ≤ tablet < 1024 px ≤ desktop. Without a window: phone. */
export function useBreakpoint(): Breakpoint {
  const tabletUp = useMediaQuery(MEDIA.tabletUp);
  const desktopUp = useMediaQuery(MEDIA.desktopUp);
  if (desktopUp) return "desktop";
  if (tabletUp) return "tablet";
  return "phone";
}
