import type { HTMLAttributes, PropsWithChildren } from "react";

export function InlineError({ children, className = "", ...props }: PropsWithChildren<HTMLAttributes<HTMLParagraphElement>>) {
  return <p {...props} className={`inline-error ${className}`.trim()} role="alert">{children}</p>;
}
