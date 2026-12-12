import { Fragment } from "react";

const FIRST_SLOT = 0xe000;
const SLOTS = /([-])/;

/**
 * A placeholder for a message parameter whose value is user text (a name, a
 * login, a reason): pass it as the parameter, then render the translated
 * text with `Isolated`, which puts the value back inside `<bdi>`.
 */
export function slot(index: number): string {
  return String.fromCharCode(FIRST_SLOT + index);
}

/**
 * Translated text with user-controlled values isolated in `<bdi>`, so a
 * right-to-left or neutral-heavy name never reorders the sentence around it.
 */
export function Isolated({ text, values }: { text: string; values: readonly string[] }) {
  return (
    <>
      {text.split(SLOTS).map((part, index) => {
        const code = part.length === 1 ? part.charCodeAt(0) - FIRST_SLOT : -1;
        const value = code >= 0 && code < values.length ? values[code] : undefined;
        return value !== undefined ? <bdi key={index}>{value}</bdi> : <Fragment key={index}>{part}</Fragment>;
      })}
    </>
  );
}
