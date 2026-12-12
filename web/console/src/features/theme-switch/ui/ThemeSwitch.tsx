import { useId } from "react";
import { useI18n } from "@/shared/i18n";
import { THEMES, isTheme, type ThemePreference } from "@/shared/lib";
import { Select } from "@/shared/ui";

export function ThemeSwitch({ value, onChange }: { value: ThemePreference; onChange: (theme: ThemePreference) => void }) {
  const { t } = useI18n();
  const id = useId();
  return (
    <div className="inline-control">
      <label htmlFor={id} className="sr-only">{t("app.theme")}</label>
      <Select id={id} value={value} data-testid="app-theme-select" title={t("app.theme")}
        onChange={(event) => {
          if (isTheme(event.target.value)) onChange(event.target.value);
        }}>
        {THEMES.map((theme) => <option key={theme} value={theme}>{t(`theme.${theme}`)}</option>)}
      </Select>
    </div>
  );
}
