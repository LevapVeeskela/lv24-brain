import { createContext, useContext, type ComponentType, type ReactNode } from "react";
import { useI18n } from "../../i18n";
import { safeExternalHref, safeInternalPath } from "../../lib/safeUrl";
import { Notice } from "../Notice";

/**
 * Deliberately small Markdown subset (copied from the desktop): headings,
 * fenced code, unordered lists and paragraphs, plus inline code, links and
 * images. Everything renders as React text nodes and elements, never raw
 * HTML injection, so markup in a body is shown as text.
 *
 * - In-app links (`/path`) render through the injected link component (the
 *   app passes its router link); external ones (http, https, mailto) open a
 *   new tab with `rel="noopener noreferrer"`; anything else is text.
 * - Images: only inline raster `data:` URIs (the CSP blocks remote ones).
 * - The inline scanner is linear; labels over 500 and URLs over 2048
 *   characters render as text; bodies over 1 MiB are truncated.
 */

export const MAX_BODY_LENGTH = 1024 * 1024;
export const MAX_LABEL_LENGTH = 500;
export const MAX_URL_LENGTH = 2048;
const MAX_CODE_LENGTH = 500;
const DATA_IMAGE = /^data:image\/(?:png|gif|jpeg|webp);base64,[a-z0-9+/=]+$/i;

export interface InAppLinkProps { to: string; className?: string; children: ReactNode }

function PlainInAppLink({ to, className, children }: InAppLinkProps) {
  return <a href={to} className={className}>{children}</a>;
}

const LinkContext = createContext<ComponentType<InAppLinkProps>>(PlainInAppLink);

/** Supplies the component that renders in-app links (the app passes its router link). */
export const MarkdownLinkProvider = LinkContext.Provider;

export interface InlineImageProps { src: string; alt: string }

function PlainImage({ src, alt }: InlineImageProps) {
  return <img src={src} alt={alt} />;
}

const ImageContext = createContext<ComponentType<InlineImageProps>>(PlainImage);

/**
 * Supplies the component that renders an inline image whose source passed
 * `safeImageSrc` (default: an `<img>`). A page showing untrusted text can
 * pass one that renders the alt text instead.
 */
export const MarkdownImageProvider = ImageContext.Provider;

/** The image source to render, or `null` unless it is an inline raster `data:` URI. */
export function safeImageSrc(raw: string): string | null {
  const url = raw.trim();
  return url.length <= MAX_BODY_LENGTH && DATA_IMAGE.test(url) ? url : null;
}

export type InlineToken =
  | { type: "text"; text: string }
  | { type: "code"; text: string }
  | { type: "link"; label: string; url: string }
  | { type: "image"; alt: string; url: string };

/** For each position, the index of the next character matching `test` at or after it (or `length`). */
function nextIndex(text: string, test: (char: string) => boolean): Int32Array {
  const next = new Int32Array(text.length + 1);
  next[text.length] = text.length;
  for (let index = text.length - 1; index >= 0; index -= 1) {
    next[index] = test(text[index] ?? "") ? index : (next[index + 1] ?? text.length);
  }
  return next;
}

/**
 * Counts the scanner's work for tests (the linear-time guard counts steps,
 * not milliseconds). Production calls pass nothing: the counts live in local
 * integers and are added to the meter once at the end, so the hot loops get
 * no extra branch or allocation.
 */
export interface ScanMeter {
  steps: number;
}

/**
 * Linear inline scanner: one pass with precomputed "next delimiter" tables,
 * so every position is examined a constant number of times.
 */
export function parseInline(text: string, meter?: ScanMeter): InlineToken[] {
  const length = text.length;
  // Steps: each table costs one step per character; each lookup and each main-loop iteration one step.
  let lookups = 0;
  let iterations = 0;
  let tables = 0;
  const table = (test: (char: string) => boolean): Int32Array => {
    tables += length + 1;
    return nextIndex(text, test);
  };
  const nextTick = table((char) => char === "`");
  const nextClose = table((char) => char === "]");
  const nextOpen = table((char) => char === "[");
  const nextParen = table((char) => char === ")");
  const nextBreak = table((char) => char === "\n");
  const nextSpace = table((char) => char === " " || char === "\t" || char === "\n" || char === "\r");
  const at = (next: Int32Array, index: number): number => {
    lookups += 1;
    return index > length ? length : (next[index] ?? length);
  };

  const tokens: InlineToken[] = [];
  let plainStart = 0;
  const flush = (end: number): void => {
    if (end > plainStart) tokens.push({ type: "text", text: text.slice(plainStart, end) });
  };

  /** `[label](url)` starting at `open`; returns the end index or -1. */
  const bracket = (open: number): { label: string; url: string; end: number } | null => {
    const close = at(nextClose, open + 1);
    if (close >= length || close - open - 1 > MAX_LABEL_LENGTH) return null;
    if (at(nextBreak, open + 1) < close || at(nextOpen, open + 1) < close) return null;
    if (text[close + 1] !== "(") return null;
    const urlStart = close + 2;
    const paren = at(nextParen, urlStart);
    if (paren >= length || paren === urlStart || paren - urlStart > MAX_URL_LENGTH) return null;
    if (at(nextSpace, urlStart) < paren) return null;
    return { label: text.slice(open + 1, close), url: text.slice(urlStart, paren), end: paren + 1 };
  };

  let index = 0;
  while (index < length) {
    iterations += 1;
    const char = text[index];
    if (char === "`") {
      const close = at(nextTick, index + 1);
      if (close < length && close > index + 1 && close - index - 1 <= MAX_CODE_LENGTH && at(nextBreak, index + 1) > close) {
        flush(index);
        tokens.push({ type: "code", text: text.slice(index + 1, close) });
        index = close + 1;
        plainStart = index;
        continue;
      }
    } else if (char === "!" && text[index + 1] === "[") {
      const match = bracket(index + 1);
      if (match) {
        flush(index);
        tokens.push({ type: "image", alt: match.label, url: match.url });
        index = match.end;
        plainStart = index;
        continue;
      }
    } else if (char === "[") {
      const match = bracket(index);
      if (match && match.label.length > 0) {
        flush(index);
        tokens.push({ type: "link", label: match.label, url: match.url });
        index = match.end;
        plainStart = index;
        continue;
      }
    }
    index += 1;
  }
  flush(length);
  if (meter) meter.steps += tables + lookups + iterations;
  return tokens;
}

function InlineContent({ text }: { text: string }) {
  const InAppLink = useContext(LinkContext);
  const InlineImage = useContext(ImageContext);
  return (
    <>
      {parseInline(text).map((token, key) => {
        switch (token.type) {
          case "text":
            return token.text;
          case "code":
            return <code key={key}>{token.text}</code>;
          case "image": {
            const src = safeImageSrc(token.url);
            return src ? <InlineImage key={key} src={src} alt={token.alt} /> : `[${token.alt || token.url}]`;
          }
          case "link": {
            if (token.url.startsWith("#") && /^#[\w-]{1,200}$/.test(token.url)) {
              return <a key={key} href={token.url}>{token.label}</a>;
            }
            const internal = safeInternalPath(token.url);
            if (internal) return <InAppLink key={key} to={internal}>{token.label}</InAppLink>;
            const external = safeExternalHref(token.url);
            if (external) {
              return <a key={key} href={external} rel="noopener noreferrer" target="_blank">{token.label}</a>;
            }
            return token.label;
          }
          default:
            return null;
        }
      })}
    </>
  );
}

interface Block {
  type: "heading" | "paragraph" | "code" | "list";
  lines: string[];
}

/** The first MAX_BODY_LENGTH UTF-16 units, cut on a code-point boundary (never half a surrogate pair). */
export function truncateBody(body: string): string {
  if (body.length <= MAX_BODY_LENGTH) return body;
  const last = body.charCodeAt(MAX_BODY_LENGTH - 1);
  const end = last >= 0xd800 && last <= 0xdbff ? MAX_BODY_LENGTH - 1 : MAX_BODY_LENGTH;
  return body.slice(0, end);
}

export function MarkdownBody({ body, className = "record-body" }: { body: string; className?: string }) {
  const { t } = useI18n();
  const truncated = body.length > MAX_BODY_LENGTH;
  const source = truncated ? truncateBody(body) : body;
  const blocks = splitBlocks(source);
  return (
    <div className={className}>
      {blocks.length === 0 ? <p className="muted">{source}</p> : blocks.map((block, index) => renderBlock(block, index))}
      {truncated && <Notice variant="warning" data-testid="markdown-truncated">{t("markdown.truncated")}</Notice>}
    </div>
  );
}

function renderBlock(block: Block, index: number): ReactNode {
  const text = block.lines.join("\n");
  switch (block.type) {
    case "heading": {
      const match = /^(#{1,4})\s+(.*)$/.exec(block.lines[0] ?? "");
      const level = match?.[1]?.length ?? 2;
      const content = <InlineContent text={match?.[2] ?? text} />;
      return level <= 2 ? <h3 key={index}>{content}</h3> : <h4 key={index}>{content}</h4>;
    }
    case "code":
      return <pre className="record-code" key={index}><code>{text}</code></pre>;
    case "list":
      return (
        <ul key={index}>
          {block.lines.map((line, itemIndex) => <li key={itemIndex}><InlineContent text={line.replace(/^\s*[-*]\s+/, "")} /></li>)}
        </ul>
      );
    default:
      return <p key={index}><InlineContent text={text} /></p>;
  }
}

function splitBlocks(body: string): Block[] {
  const lines = body.replace(/\r\n?/g, "\n").split("\n");
  const blocks: Block[] = [];
  let current: Block | null = null;
  let inCode = false;
  const flush = (): void => {
    if (current && current.lines.length > 0) blocks.push(current);
    current = null;
  };
  for (const line of lines) {
    if (line.trimStart().startsWith("```")) {
      flush();
      if (inCode) {
        inCode = false;
      } else {
        current = { type: "code", lines: [] };
        inCode = true;
      }
      continue;
    }
    if (inCode) {
      current?.lines.push(line);
      continue;
    }
    if (line.trim() === "") {
      flush();
      continue;
    }
    if (/^#{1,4}[ \t]/.test(line)) {
      flush();
      blocks.push({ type: "heading", lines: [line] });
      continue;
    }
    if (/^[ \t]*[-*][ \t]/.test(line)) {
      if (current?.type !== "list") {
        flush();
        current = { type: "list", lines: [] };
      }
      current.lines.push(line);
      continue;
    }
    if (current?.type !== "paragraph") {
      flush();
      current = { type: "paragraph", lines: [] };
    }
    current.lines.push(line);
  }
  flush();
  return blocks;
}
