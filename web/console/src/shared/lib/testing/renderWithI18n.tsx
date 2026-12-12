import type { ReactNode } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router";
import { I18nProvider, type Locale } from "../../i18n";

/** Static markup of `node` inside I18n and a memory router. Test-only module. */
export function renderStatic(node: ReactNode, options: { locale?: Locale; path?: string } = {}): string {
  return renderToStaticMarkup(
    <MemoryRouter initialEntries={[options.path ?? "/"]}>
      <I18nProvider locale={options.locale ?? "en"} onLocaleChange={() => undefined}>{node}</I18nProvider>
    </MemoryRouter>,
  );
}
