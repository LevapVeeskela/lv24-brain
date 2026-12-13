import { readFileSync, writeFileSync } from "node:fs";
import type { Reporter, TestCase, TestResult } from "@playwright/test/reporter";

/**
 * A failed locator assertion makes Playwright write `error-context.md` with an
 * accessibility snapshot of the page, and that snapshot lists the value of
 * every text box, a password field included (checked with Playwright 1.66:
 * `- textbox "Password": <the typed value>`). This reporter rewrites the file
 * as soon as the test ends, keeping the structure and dropping every value.
 */
const TEXTBOX_VALUE = /^(\s*- (?:textbox|searchbox|combobox)\b[^\n]*?): .*$/gm;

export function redactSnapshot(markdown: string): string {
  return markdown.replace(TEXTBOX_VALUE, "$1: [value removed]");
}

export default class RedactReporter implements Reporter {
  onTestEnd(_test: TestCase, result: TestResult): void {
    for (const attachment of result.attachments) {
      if (attachment.name !== "error-context" || !attachment.path) continue;
      const markdown = readFileSync(attachment.path, "utf8");
      const redacted = redactSnapshot(markdown);
      if (redacted !== markdown) writeFileSync(attachment.path, redacted, "utf8");
    }
  }

  printsToStdio(): boolean {
    return false;
  }
}
