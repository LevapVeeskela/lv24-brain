/**
 * Text for a case- and accent-insensitive search that gives the same answer
 * in every locale: compatibility decomposition (NFKD), combining marks
 * removed, and the locale-independent `toLowerCase`. The Turkish dotless ı
 * folds to i, so "ı", "I", "İ" and "i" match each other.
 */
export function foldForSearch(text: string): string {
  return text.normalize("NFKD").replace(/\p{M}+/gu, "").toLowerCase().replace(/ı/g, "i");
}

/** Whether any of `texts` contains the typed search (trimmed and folded); an empty search matches. */
export function matchesSearch(search: string, texts: readonly string[]): boolean {
  const needle = foldForSearch(search.trim());
  return needle === "" || texts.some((text) => foldForSearch(text).includes(needle));
}
