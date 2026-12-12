import type { ReactNode } from "react";
import { useI18n } from "@/shared/i18n";
import { MarkdownBody, MarkdownImageProvider, MarkdownLinkProvider, type InlineImageProps } from "@/shared/ui";

/** An in-app link written in an untrusted body: its label as plain text, no navigation. */
function TextOnlyLink({ children }: { to: string; className?: string; children: ReactNode }) {
  return <span>{children}</span>;
}

/** An inline image in an untrusted body: its alt text (or "[image]"), never the picture. */
function TextOnlyImage({ alt }: InlineImageProps) {
  const { t } = useI18n();
  return <span className="inbox-image-alt" data-testid="inbox-image-alt">[{alt.trim() || t("inbox.image")}]</span>;
}

/**
 * Markdown of a proposal body or section: text drawn from sessions and
 * connections. An in-app link (`/admin/...`) renders as plain text, not a
 * link the owner could be lured into following, and an inline image as its
 * alt text, so a body cannot show a picture that imitates the console.
 * External links stay (new tab, `noopener`), as the shared component already
 * restricts them.
 */
export function UntrustedMarkdown({ body, className }: { body: string; className?: string }) {
  return (
    <MarkdownLinkProvider value={TextOnlyLink}>
      <MarkdownImageProvider value={TextOnlyImage}>
        <MarkdownBody body={body} className={className} />
      </MarkdownImageProvider>
    </MarkdownLinkProvider>
  );
}
