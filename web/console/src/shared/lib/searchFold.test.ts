import { describe, expect, it } from "vitest";
import { foldForSearch, matchesSearch } from "./searchFold";

describe("search folding", () => {
  it("folds case and accents the same in every locale", () => {
    expect(foldForSearch("Émile")).toBe("emile");
    expect(foldForSearch("é")).toBe("e");
    expect(foldForSearch("ＡＢＣ")).toBe("abc");
    expect(foldForSearch("Ёлка")).toBe("елка");
    expect(foldForSearch("İstanbul")).toBe("istanbul");
    expect(foldForSearch("ılık")).toBe("ilik");
  });

  it("matches a typed search inside any of the texts", () => {
    expect(matchesSearch("  emi ", ["Émile"])).toBe(true);
    expect(matchesSearch("ПЁТР", ["пётр"])).toBe(true);
    expect(matchesSearch("петр", ["Пётр"])).toBe(true);
    expect(matchesSearch("ISTAN", ["istanbul"])).toBe(true);
    expect(matchesSearch("ıstan", ["İSTANBUL"])).toBe(true);
    expect(matchesSearch("", [])).toBe(true);
    expect(matchesSearch("x", ["abc"])).toBe(false);
  });
});
