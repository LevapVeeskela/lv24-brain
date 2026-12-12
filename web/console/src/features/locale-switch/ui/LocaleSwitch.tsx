import { useId } from "react";
import { LOCALES, isLocale, useI18n } from "@/shared/i18n";
import { Select } from "@/shared/ui";

/** Language select; the choice is persisted by the owner of `setLocale`. */
export function LocaleSwitch() {
  const { t, locale, setLocale } = useI18n();
  const id = useId();
  return (
    <div className="inline-control">
      <label htmlFor={id} className="sr-only">{t("app.language")}</label>
      <Select id={id} value={locale} data-testid="app-locale-select" title={t("app.language")}
        onChange={(event) => {
          if (isLocale(event.target.value)) setLocale(event.target.value);
        }}>
        {LOCALES.map((value) => <option key={value} value={value} lang={value}>{t(`locale.${value}`)}</option>)}
      </Select>
    </div>
  );
}
