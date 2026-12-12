import { describe, expect, it } from "vitest";
import { renderStatic } from "../../lib/testing";
import {
  MAX_BODY_LENGTH, MarkdownBody, MarkdownImageProvider, MarkdownLinkProvider, parseInline, safeImageSrc, truncateBody, type InAppLinkProps, type InlineImageProps,
} from "./MarkdownBody";

const render = (body: string) => renderStatic(<MarkdownBody body={body} />);
const PNG = "data:image/png;base64,iVBORw0KGgo=";

describe("MarkdownBody", () => {
  it("renders headings, lists, code and paragraphs", () => {
    const html = render("# Title\n\n- one\n- two\n\n```\ncode\n```\n\ntext with `inline`");
    expect(html).toContain("<h3>Title</h3>");
    expect(html).toContain("<li>one</li>");
    expect(html).toContain("<code>code</code>");
    expect(html).toContain("<p>text with <code>inline</code></p>");
  });

  it("renders a <script> body as text (acceptance 7)", () => {
    const html = render("<script>alert(1)</script>");
    expect(html).not.toContain("<script");
    expect(html).toContain("&lt;script&gt;alert(1)&lt;/script&gt;");
  });

  it("renders an <img onerror> body as text (acceptance 7)", () => {
    const html = render('<img src=x onerror="alert(1)">');
    expect(html).not.toContain("<img");
    expect(html).toContain("&lt;img src=x onerror=");
  });

  it.each(["javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,x", "vbscript:x", "//evil.example.test/x",
    "/\\evil.example.test", "/\\/evil.example.test", "https:/evil.example.test",
    "/..//evil.example.test", "/.//evil.example.test", "/a/..//evil.example.test", "/%2e%2e//evil.example.test",
    "https://bank.example.test@evil.example.test/"])("renders [click](%s) as text", (url) => {
    const html = render(`[click](${url})`);
    expect(html).not.toContain("<a");
    expect(html).toContain("click");
  });

  it("opens external links in a new tab with rel=noopener noreferrer", () => {
    expect(render("[docs](https://example.test/docs)")).toContain(
      '<a href="https://example.test/docs" rel="noopener noreferrer" target="_blank">docs</a>',
    );
  });

  it("renders in-app links through the injected link component, in the same tab", () => {
    const Probe = ({ to, children }: InAppLinkProps) => <a data-router-link={to}>{children}</a>;
    const html = renderStatic(
      <MarkdownLinkProvider value={Probe}><MarkdownBody body="[record](/knowledge/note/n1)" /></MarkdownLinkProvider>,
    );
    expect(html).toContain('<a data-router-link="/knowledge/note/n1">record</a>');
    expect(render("[record](/knowledge/note/n1)")).toContain('<a href="/knowledge/note/n1">record</a>');
  });

  it("does not render a remote image, only a data: raster image", () => {
    const remote = render("![tracker](https://example.test/pixel.png)");
    expect(remote).not.toContain("<img");
    expect(remote).toContain("[tracker]");
    expect(render(`![dot](${PNG})`)).toContain(`<img src="${PNG}" alt="dot"/>`);
    expect(render("![svg](data:image/svg+xml;base64,PHN2Zz4=)")).not.toContain("<img");
    expect(safeImageSrc("https://example.test/a.png")).toBeNull();
  });

  it("renders an allowed image through the injected image component", () => {
    const AltOnly = ({ alt }: InlineImageProps) => <span>alt:{alt}</span>;
    const html = renderStatic(<MarkdownImageProvider value={AltOnly}><MarkdownBody body={`![dot](${PNG})`} /></MarkdownImageProvider>);
    expect(html).not.toContain("<img");
    expect(html).toContain("alt:dot");
  });

  it("renders over-long labels and URLs as text", () => {
    expect(parseInline(`[${"a".repeat(501)}](https://example.test)`)).toEqual([{ type: "text", text: `[${"a".repeat(501)}](https://example.test)` }]);
    expect(parseInline(`[a](https://example.test/${"x".repeat(2048)})`)[0]?.type).toBe("text");
    expect(parseInline("[a](https://example.test/x)")).toEqual([{ type: "link", label: "a", url: "https://example.test/x" }]);
  });

  it("cuts an over-long body on a code-point boundary", () => {
    const body = "x".repeat(MAX_BODY_LENGTH - 1) + "😀" + "tail";
    const cut = truncateBody(body);
    expect(cut.length).toBe(MAX_BODY_LENGTH - 1);
    expect(cut.at(-1)).toBe("x");
    expect(truncateBody("y".repeat(MAX_BODY_LENGTH + 5)).length).toBe(MAX_BODY_LENGTH);
  });

  it("truncates a body over 1 MiB with a notice", () => {
    const html = render("x".repeat(MAX_BODY_LENGTH + 10));
    expect(html).toContain('data-testid="markdown-truncated"');
    expect(html).toContain("only the beginning is shown");
  });
});

describe("inline scanner performance", () => {
  const time = (input: string): number => {
    const start = performance.now();
    parseInline(input);
    return performance.now() - start;
  };
  const adversarial: Array<[string, (n: number) => string]> = [
    ["[ repeated", (n) => "[".repeat(n)],
    ["![ repeated", (n) => "![".repeat(n)],
    ["[a]( repeated", (n) => "[a](".repeat(n / 2)],
    ["backticks", (n) => "`".repeat(n)],
    ["unclosed label", (n) => `[${"a".repeat(n)}`],
  ];

  it.each(adversarial)("%s at 200k stays well under 250 ms", (_name, make) => {
    parseInline(make(1000));
    expect(time(make(200_000))).toBeLessThan(250);
  });

  // The scanner is called directly, so the 1 MiB body cut does not apply. 1M and 4M
  // characters make the linear time measurable (tens of ms) without a timer floor.
  it.each(adversarial)("%s grows linearly (4x input, under 8x time)", (_name, make) => {
    const best = (n: number) => {
      const input = make(n);
      parseInline(input);
      return Math.min(...Array.from({ length: 3 }, () => time(input)));
    };
    const small = best(1_000_000);
    const large = best(4_000_000);
    expect(small).toBeGreaterThan(0);
    // Linear is ~4x the time, quadratic ~16x: 8x separates the two.
    expect(large).toBeLessThanOrEqual(small * 8);
  });
});
