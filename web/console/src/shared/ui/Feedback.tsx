import { createContext, useCallback, useContext, useMemo, useRef, useState, type PropsWithChildren } from "react";
import { useI18n } from "../i18n";
import { Button } from "./Button";

type Variant = "success" | "error";
/** Optional inline action, such as Undo; running it also dismisses the message. */
export interface FeedbackAction { label: string; run: () => void }
export interface FeedbackMessage { id: number; text: string; variant: Variant; action?: FeedbackAction; onDismiss?: () => void }
/** Most messages shown at once; the oldest is dropped first. */
const MAX_MESSAGES = 4;

/** Adds `incoming` unless the same message (text, variant, callbacks by identity) is shown. */
export function enqueueFeedback(
  current: readonly FeedbackMessage[],
  incoming: Omit<FeedbackMessage, "id">,
  nextId: number,
): { messages: FeedbackMessage[]; id: number } {
  const existing = current.find(
    (item) =>
      item.text === incoming.text &&
      item.variant === incoming.variant &&
      item.action === incoming.action &&
      item.onDismiss === incoming.onDismiss,
  );
  if (existing) return { messages: [...current], id: existing.id };
  return { messages: [...current.slice(-(MAX_MESSAGES - 1)), { ...incoming, id: nextId }], id: nextId };
}

interface FeedbackChannel {
  /** Returns the message id, so a caller can dismiss a message that went stale. */
  notify: (message: string, variant?: Variant, action?: FeedbackAction, onDismiss?: () => void) => number;
  dismiss: (id: number) => void;
}
const FeedbackContext = createContext<FeedbackChannel | null>(null);

/** In-memory only. Messages persist across routes, never across reloads. */
export function FeedbackProvider({ children }: PropsWithChildren) {
  const { t } = useI18n();
  const [messages, setMessages] = useState<FeedbackMessage[]>([]);
  const messagesRef = useRef<FeedbackMessage[]>([]);
  const nextId = useRef(0);
  const [announcement, setAnnouncement] = useState({ polite: "", assertive: "" });
  const commit = useCallback((next: FeedbackMessage[]) => {
    messagesRef.current = next;
    setMessages(next);
  }, []);
  const notify = useCallback((message: string, variant: Variant = "success", action?: FeedbackAction, onDismiss?: () => void) => {
    const next = enqueueFeedback(messagesRef.current, { text: message, variant, action, onDismiss }, nextId.current + 1);
    if (next.id > nextId.current) {
      nextId.current = next.id;
      commit(next.messages);
      setAnnouncement(variant === "error" ? { polite: "", assertive: message } : { polite: message, assertive: "" });
    }
    return next.id;
  }, [commit]);
  const dismiss = useCallback((id: number) => {
    commit(messagesRef.current.filter((message) => message.id !== id));
  }, [commit]);
  const channel = useMemo(() => ({ notify, dismiss }), [notify, dismiss]);
  return (
    <FeedbackContext.Provider value={channel}>
      {children}
      {/* Persistent live regions: always in the DOM, so screen readers announce text put into them. */}
      <div className="sr-only" role="status" aria-live="polite" aria-atomic="true" data-testid="feedback-live-polite">
        {announcement.polite}
      </div>
      <div className="sr-only" role="alert" aria-live="assertive" aria-atomic="true" data-testid="feedback-live-assertive">
        {announcement.assertive}
      </div>
      <aside className="feedback-channel" aria-label={t("feedback.title")} data-testid="feedback-channel">
        {messages.map((message) => (
          <div key={message.id} className={`feedback-message feedback-${message.variant}`}
            data-testid={`feedback-${message.id}`} data-variant={message.variant}>
            <span>{message.text}</span>
            {message.action ? (
              <Button variant="link" data-testid={`feedback-${message.id}-action`} onClick={() => {
                dismiss(message.id);
                message.action?.run();
              }}>
                {message.action.label}
              </Button>
            ) : null}
            <Button variant="ghost" data-testid={`feedback-${message.id}-dismiss`} onClick={() => {
              dismiss(message.id);
              message.onDismiss?.();
            }}>
              {t("common.dismiss")}
            </Button>
          </div>
        ))}
      </aside>
    </FeedbackContext.Provider>
  );
}

export function useFeedback(): FeedbackChannel {
  const channel = useContext(FeedbackContext);
  if (!channel) throw new Error("FeedbackProvider is required");
  return channel;
}
