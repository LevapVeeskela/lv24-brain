import { useI18n } from "@/shared/i18n";
import { formatDateTime, formatDuration, formatNumber } from "@/shared/lib";
import type { SessionEvent } from "@/entities/work-session";
import { eventKindText, eventParts, type EventField } from "../model/events";

function FieldValue({ field }: { field: EventField }) {
  const { t, locale } = useI18n();
  const { value, format } = field;
  if (typeof value === "boolean") return <>{t(value ? "sessions.field.yes" : "sessions.field.no")}</>;
  if (typeof value === "number") {
    if (format === "duration") return <>{formatDuration(value, locale)}</>;
    return <>{formatNumber(value, locale)}</>;
  }
  return <>{value}</>;
}

/** One timeline event: time, kind, its metadata, captured content collapsed, unknown fields raw. */
export function EventRow({ event }: { event: SessionEvent }) {
  const { t, locale } = useI18n();
  const parts = eventParts(event, t);
  return (
    <li className="session-event" data-kind={event.kind} data-testid="session-event">
      <time dateTime={event.at}>{formatDateTime(event.at, locale)}</time>
      <span className="session-event-kind">{eventKindText(event.kind, t)}</span>
      <div className="session-event-body">
        {parts.known.length > 0 && (
          <dl className="session-event-fields">
            {parts.known.map((field) => (
              <div key={field.name} data-testid={`session-event-field-${field.name}`}>
                <dt>{field.label}</dt>
                <dd><FieldValue field={field} /></dd>
              </div>
            ))}
          </dl>
        )}
        {parts.captured.length > 0 && (
          <details className="session-event-captured" data-testid="session-event-captured">
            <summary>{t("sessions.event.captured", { count: parts.captured.length })}</summary>
            <p className="muted small">{t("sessions.event.capturedNote")}</p>
            {parts.captured.map((field) => (
              <div key={field.name} className="session-event-capture">
                <strong>{field.label}</strong>
                <pre>{String(field.value)}</pre>
              </div>
            ))}
          </details>
        )}
        {parts.other.length > 0 && (
          <dl className="session-event-fields session-event-other" data-testid="session-event-other">
            <dt className="muted">{t("sessions.event.other")}</dt>
            {parts.other.map((field) => (
              <dd key={field.name}><code>{field.name}</code>: <code>{String(field.value)}</code></dd>
            ))}
          </dl>
        )}
      </div>
    </li>
  );
}
