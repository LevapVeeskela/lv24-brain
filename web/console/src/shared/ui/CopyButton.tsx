import { useEffect, useRef, useState, type ButtonHTMLAttributes } from "react";
import { useI18n } from "../i18n";
import { copyText, type ClipboardLike } from "../lib/clipboard";
import { Button } from "./Button";

type CopyState = "idle" | "copied" | "failed";

/** Copies `value`; the label confirms for two seconds. */
export function CopyButton({
  value,
  label,
  clipboard,
  ...props
}: Omit<ButtonHTMLAttributes<HTMLButtonElement>, "value" | "onClick"> & {
  value: string;
  label?: string;
  clipboard?: ClipboardLike | null;
}) {
  const { t } = useI18n();
  const [state, setState] = useState<CopyState>("idle");
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => {
    if (timer.current) clearTimeout(timer.current);
  }, []);
  const text = state === "copied" ? t("common.copied") : state === "failed" ? t("common.copyFailed") : label ?? t("common.copy");
  return (
    <Button {...props} variant="secondary" aria-live="polite" onClick={async () => {
      const ok = await copyText(value, clipboard);
      setState(ok ? "copied" : "failed");
      if (timer.current) clearTimeout(timer.current);
      timer.current = setTimeout(() => setState("idle"), 2000);
    }}>
      {text}
    </Button>
  );
}
