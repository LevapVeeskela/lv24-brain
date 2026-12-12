import { Link } from "react-router";
import type { InAppLinkProps } from "@/shared/ui";

/** Router link for in-app links inside rendered Markdown (injected into shared/ui). */
export function InAppLink({ to, className, children }: InAppLinkProps) {
  return <Link to={to} className={className}>{children}</Link>;
}
