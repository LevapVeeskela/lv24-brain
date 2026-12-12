import { describe, expect, it } from "vitest";
import { recordReview } from "./review";

describe("recordReview", () => {
  it("counts a person's write as reviewed whatever the flag says", () => {
    expect(recordReview({ origin: "", reviewed: false })).toBe("reviewed");
    expect(recordReview({ origin: "human", reviewed: false })).toBe("reviewed");
  });

  it("quarantines an unreviewed agent, connector or import write until it is reviewed", () => {
    for (const origin of ["agent", "connector", "import"]) {
      expect(recordReview({ origin, reviewed: false })).toBe("unreviewed");
      expect(recordReview({ origin, reviewed: true })).toBe("reviewed");
    }
  });

  it("quarantines an unknown origin even when marked reviewed", () => {
    expect(recordReview({ origin: "robot", reviewed: true })).toBe("unknownOrigin");
  });
});
