import { useId } from "react";
import { LOCALES, isLocale, useI18n } from "@/shared/i18n";
import { Select } from "@/shared/ui";

/**
 * Language select; the choice is persisted by the owner of `setLocale`.
 * While a language downloads the select shows the choice and is busy; the
 * page keeps the current language until the download ends.
 */
export function LocaleSwitch() {
  const { t, locale, setLocale, pendingLocale } = useI18n();
  const id = useId();
  return (
    <div className="inline-control">
      <label htmlFor={id} className="sr-only">{t("app.language")}</label>
      <Select id={id} value={pendingLocale ?? locale} data-testid="app-locale-select" title={t("app.language")}
        aria-busy={pendingLocale ? true : undefined}
        onChange={(event) => {
          if (isLocale(event.target.value)) setLocale(event.target.value);
        }}>
        {LOCALES.map((value) => <option key={value} value={value} lang={value}>{t(`locale.${value}`)}</option>)}
      </Select>
      <span className="sr-only" role="status" data-testid="app-locale-status">
        {pendingLocale ? t("app.languageLoading", { language: t(`locale.${pendingLocale}`) }) : ""}
      </span>
    </div>
  );
}
