// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { accessibilityProblems, accessibleName } from "./a11y";
import { axeCheck, axeProblems } from "./axe";

function mount(html: string): HTMLElement {
  const root = document.createElement("div");
  root.innerHTML = html;
  document.body.appendChild(root);
  return root;
}

afterEach(() => {
  document.body.innerHTML = "";
});

describe("accessibility rules (test helper)", () => {
  it("passes named controls, links, dialogs and resolving references", () => {
    const root = mount(`
      <label for="q">Search</label><input id="q" aria-describedby="q-hint" /><p id="q-hint">Hint</p>
      <label>Role <select><option>x</option></select></label>
      <input aria-label="Filter" />
      <button type="button" aria-label="Close"><svg aria-hidden="true"></svg></button>
      <a href="/x"><img src="data:," alt="Home" /></a>
      <dialog open aria-labelledby="t"><h2 id="t">Disable bob</h2><button>Cancel</button></dialog>
      <div role="dialog" aria-modal="true" aria-label="Menu"></div>
      <span tabindex="-1">skip target</span>
      <input type="hidden" />`);
    expect(accessibilityProblems(root)).toEqual([]);
    expect(accessibleName(root.querySelector("#q") as Element)).toBe("Search");
  });

  it("reports each kind of problem", () => {
    const root = mount(`
      <input data-testid="bare" />
      <button data-testid="icon"><svg aria-hidden="true"></svg></button>
      <a href="/y"></a>
      <button><a href="/z">nested</a></button>
      <dialog open></dialog>
      <div role="dialog" aria-label="Sheet"></div>
      <img src="data:," />
      <span tabindex="2">x</span>
      <div aria-hidden="true"><button>hidden but focusable</button></div>
      <input aria-label="A" aria-describedby="nowhere" />
      <label for="ghost">Ghost</label>
      <span id="twice"></span><span id="twice"></span>`);
    const problems = accessibilityProblems(root);
    for (const expected of [
      'data-testid="bare">: form control without a label',
      'data-testid="icon">: button or link without a name',
      "<a>: button or link without a name",
      "interactive element inside another",
      "<dialog>: dialog without a title",
      "dialog without aria-modal",
      "image without alt",
      "positive tabindex",
      "focusable inside aria-hidden",
      "aria-describedby points to missing #nowhere",
      "label for missing #ghost",
      "#twice: id used 2 times",
    ]) expect(problems.some((problem) => problem.includes(expected)), expected).toBe(true);
  });

  it("ignores what is hidden or in a closed dialog", () => {
    const root = mount(`<div hidden><input /></div><dialog><button></button></dialog>`);
    expect(accessibilityProblems(root)).toEqual([]);
  });
});

describe("axe-core in jsdom (test helper)", () => {
  it("reports violations and leaves a clean fragment alone", async () => {
    mount(`<img src="data:," /><button></button><label for="x">Name</label><input id="x" />`);
    const problems = await axeProblems();
    expect(problems.some((problem) => problem.startsWith("axe image-alt:"))).toBe(true);
    expect(problems.some((problem) => problem.startsWith("axe button-name:"))).toBe(true);
    expect(problems.some((problem) => problem.startsWith("axe label:"))).toBe(false);
  });

  it("runs page-level rules only when a shell is rendered", async () => {
    mount(`<p>Loose text</p>`);
    expect((await axeProblems()).filter((problem) => problem.startsWith("axe region:"))).toEqual([]);
    mount(`<div data-testid="app-shell"><p>Outside every landmark</p></div>`);
    expect((await axeProblems()).some((problem) => problem.startsWith("axe region:"))).toBe(true);
  });
});

describe("axe on a state that may change (test helper)", () => {
  it("runs on a stable state, skips a state that is gone or changes during the run", async () => {
    mount(`<button></button>`);
    const stable = await axeCheck();
    expect(stable.status === "ran" && stable.problems.some((problem) => problem.startsWith("axe button-name:"))).toBe(true);
    expect(await axeCheck(() => false)).toEqual({ status: "skipped", reason: "state gone" });
    const changing = axeCheck();
    // axe yields between rules: a change in that window must void the result.
    await Promise.resolve();
    document.body.append(document.createElement("p"));
    expect(await changing).toEqual({ status: "skipped", reason: "changed during the run" });
  });
});
