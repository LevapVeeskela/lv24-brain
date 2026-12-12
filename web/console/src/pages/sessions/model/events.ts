import type { MessageKey, MessageParams } from "@/shared/i18n";
import { ownValue } from "@/shared/lib";
import type { SessionEvent } from "@/entities/work-session";

type Translate = (key: MessageKey, params?: MessageParams) => string;

const EVENT_KIND: Record<string, MessageKey> = {
  start: "sessions.event.start",
  prompt: "sessions.event.prompt",
  tool: "sessions.event.tool",
  stop: "sessions.event.stop",
  end: "sessions.event.end",
  compact: "sessions.event.compact",
  subagent_stop: "sessions.event.subagent",
  subagent: "sessions.event.subagent",
  error: "sessions.event.error",
  reflection_asked: "sessions.event.reflectionAsked",
  takeaway_feedback: "sessions.event.takeawayFeedback",
  reflection_failed: "sessions.event.reflectionFailed",
};

/** A known event kind through its message; another one as the harness wrote it. */
export function eventKindText(kind: string, t: Translate): string {
  const key = ownValue(EVENT_KIND, kind);
  return key ? t(key) : kind;
}

/** How a known event field is shown (the fields of domain.SessionEvent). */
type FieldFormat = "number" | "duration" | "yesNo" | "text";

const FIELDS: Record<string, { key: MessageKey; format: FieldFormat }> = {
  n: { key: "sessions.field.n", format: "number" },
  chars: { key: "sessions.field.chars", format: "number" },
  hash: { key: "sessions.field.hash", format: "text" },
  tool: { key: "sessions.field.tool", format: "text" },
  ok: { key: "sessions.field.ok", format: "yesNo" },
  ms: { key: "sessions.field.ms", format: "duration" },
  trigger: { key: "sessions.field.trigger", format: "text" },
};

/** Captured content: prompt text, tool target, failing tool output. */
const CAPTURED: Record<string, MessageKey> = {
  text: "sessions.field.text",
  target: "sessions.field.target",
  out: "sessions.field.out",
};

/** An unknown string longer than this, or with a line break, is treated as captured content. */
export const MAX_INLINE_LENGTH = 80;

export interface EventField {
  name: string;
  /** The translated label; the raw key for an unknown field. */
  label: string;
  value: string | number | boolean;
  format: FieldFormat;
}

export interface EventParts {
  /** Known metadata fields, shown inline. */
  known: EventField[];
  /** Captured text, shown in a collapsed block. */
  captured: EventField[];
  /** Unknown scalar fields, shown raw under "other". */
  other: EventField[];
}

const looksCaptured = (value: unknown) => typeof value === "string" && (value.length > MAX_INLINE_LENGTH || /[\r\n]/.test(value));

/** Sorts an event's fields into known metadata, captured content and unknown fields. */
export function eventParts(event: SessionEvent, t: Translate): EventParts {
  const parts: EventParts = { known: [], captured: [], other: [] };
  for (const [name, value] of event.details) {
    const field = ownValue(FIELDS, name);
    const captured = ownValue(CAPTURED, name);
    if (captured) parts.captured.push({ name, label: t(captured), value, format: "text" });
    else if (field && !looksCaptured(value)) parts.known.push({ name, label: t(field.key), value, format: field.format });
    else if (looksCaptured(value)) parts.captured.push({ name, label: field ? t(field.key) : name, value, format: "text" });
    else parts.other.push({ name, label: name, value, format: "text" });
  }
  return parts;
}
