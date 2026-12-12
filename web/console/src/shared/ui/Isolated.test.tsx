// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { render } from "@testing-library/react";
import { useDom } from "@/shared/lib/testing/dom";
import { Isolated, slot } from "./Isolated";

useDom();

describe("isolated values", () => {
  it("puts each value back in its own bdi, in the translation's order", () => {
    const { container } = render(<p><Isolated text={`${slot(1)} renamed ${slot(0)}.`} values={["laptop", "Боб"]} /></p>);
    expect(container.textContent).toBe("Боб renamed laptop.");
    expect([...container.querySelectorAll("bdi")].map((node) => node.textContent)).toEqual(["Боб", "laptop"]);
  });

  it("leaves text without slots as it is", () => {
    const { container } = render(<p><Isolated text="plain" values={["x"]} /></p>);
    expect(container.innerHTML).toBe("<p>plain</p>");
  });
});
