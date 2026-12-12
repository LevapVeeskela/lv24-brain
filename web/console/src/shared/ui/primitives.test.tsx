import { describe, expect, it } from "vitest";
import { renderStatic } from "../lib/testing";
import { Badge } from "./Badge";
import { Button } from "./Button";
import { Card } from "./Card";
import { ConfirmDialog } from "./ConfirmDialog";
import { CopyButton } from "./CopyButton";
import { EmptyState } from "./EmptyState";
import { ErrorState } from "./ErrorState";
import { Field } from "./Field";
import { InlineError } from "./InlineError";
import { Input, TextArea } from "./Input";
import { KeyValue } from "./KeyValue";
import { LoadMore } from "./LoadMore";
import { Loading } from "./Loading";
import { Notice } from "./Notice";
import { PageHeader } from "./PageHeader";
import { ReasonDialog } from "./ReasonDialog";
import { Select } from "./Select";
import { Table } from "./Table";
import { Tabs } from "./Tabs";

describe("native primitive contracts (copied from the desktop)", () => {
  it("blocks activation while loading and keeps caller busy announcements", () => {
    const loading = renderStatic(<Button loading>Save</Button>);
    expect(loading).toContain('disabled=""');
    expect(loading).toContain('aria-busy="true"');
    expect(renderStatic(<Button>Save</Button>)).not.toContain("disabled=");
    expect(renderStatic(<Button>Save</Button>)).toContain('type="button"');
  });

  it("associates labels, hints and errors", () => {
    const html = renderStatic(<Field id="source" label="Source" required hint="Local path" error="Choose a path"><input id="source" /></Field>);
    expect(html).toContain('for="source"');
    expect(html).toContain('id="source-hint"');
    expect(html).toContain('id="source-error"');
    expect(html).toContain('role="alert"');
  });

  it("keeps inactive tab panels out of navigation", () => {
    const html = renderStatic(<Tabs label="Settings" items={[
      { id: "general", label: "General", content: <button>Language</button> },
      { id: "details", label: "Diagnostics", content: <button>Refresh</button>, testId: "tab-details" },
    ]} />);
    expect(html).toContain('role="tablist"');
    expect(html).toContain('aria-selected="true" tabindex="0"');
    expect(html).toContain('aria-selected="false" tabindex="-1"');
    expect(html).toContain('hidden=""');
    expect(html).toContain('data-testid="tab-details"');
  });

  it("honours a controlled tab selection", () => {
    const html = renderStatic(<Tabs label="x" selected="b" items={[{ id: "a", label: "A", content: "a" }, { id: "b", label: "B", content: "b" }]} />);
    expect(html).toMatch(/aria-selected="true"[^>]*>B</);
  });
});

describe("data-testid and HTML props reach the DOM", () => {
  const cases: Array<[string, React.ReactElement, string]> = [
    ["Badge", <Badge data-testid="t-badge" title="x">b</Badge>, "t-badge"],
    ["Button", <Button data-testid="t-button" name="go">b</Button>, "t-button"],
    ["Card", <Card data-testid="t-card">c</Card>, "t-card"],
    ["EmptyState", <EmptyState data-testid="t-empty" title="none" />, "t-empty"],
    ["Field", <Field data-testid="t-field" id="f" label="L"><input id="f" /></Field>, "t-field"],
    ["InlineError", <InlineError data-testid="t-error">e</InlineError>, "t-error"],
    ["Input", <Input data-testid="t-input" name="q" />, "t-input"],
    ["TextArea", <TextArea data-testid="t-textarea" />, "t-textarea"],
    ["Select", <Select data-testid="t-select"><option>a</option></Select>, "t-select"],
    ["Loading", <Loading data-testid="t-loading" label="…" />, "t-loading"],
    ["Notice", <Notice data-testid="t-notice" variant="info">n</Notice>, "t-notice"],
    ["Tabs", <Tabs data-testid="t-tabs" label="x" items={[]} />, "t-tabs"],
    ["PageHeader", <PageHeader data-testid="t-header" title="T" />, "t-header"],
    ["KeyValue", <KeyValue data-testid="t-kv" items={[{ label: "a", value: "b", testId: "t-kv-a" }]} />, "t-kv-a"],
    ["LoadMore", <LoadMore testId="t-more" shown={50} hasMore onLoadMore={() => undefined} />, "t-more-btn"],
    ["CopyButton", <CopyButton data-testid="t-copy" value="v" />, "t-copy"],
    ["ErrorState", <ErrorState data-testid="t-error-state" error={new Error("x")} />, "t-error-state"],
    ["Table", <Table data-testid="t-table" caption="c" columns={[]} rows={[]} rowKey={() => ""} layout="table" />, "t-table"],
    ["ConfirmDialog", <ConfirmDialog data-testid="t-dialog" open={false} title="T" confirmLabel="OK" cancelLabel="No"
      onConfirm={() => undefined} onCancel={() => undefined} confirmTestId="t-dialog-ok">x</ConfirmDialog>, "t-dialog-ok"],
    ["ReasonDialog", <ReasonDialog open={false} testId="t-reason" onConfirm={() => undefined} onCancel={() => undefined} />, "t-reason-input"],
  ];

  it.each(cases)("%s forwards data-testid", (_name, element, testId) => {
    expect(renderStatic(element)).toContain(`data-testid="${testId}"`);
  });

  it("forwards standard attributes through rest-spread", () => {
    expect(renderStatic(<Input name="q" aria-label="Query" />)).toContain('aria-label="Query"');
    expect(renderStatic(<Badge id="b1">b</Badge>)).toContain('id="b1"');
    expect(renderStatic(<Card aria-labelledby="h">c</Card>)).toContain('aria-labelledby="h"');
  });
});
