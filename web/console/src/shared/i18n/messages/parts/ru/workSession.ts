import type { workSessionEn } from "../workSession";

export const workSessionRu = {
  "session.status.open": "Открыта",
  "session.status.closed": "Закрыта",
  "session.status.abandoned": "Брошена",
  "session.outcome.success": "Успешно",
  "session.outcome.partial": "Частично",
  "session.outcome.failed": "Не удалось",
  "session.outcome.abandoned": "Брошена",
  "session.outcome.none": "Не указан",
  "session.visibility.private": "Личная",
  "session.visibility.project": "Видна проекту",
  "session.endReason.exit": "Агент завершился",
  "session.endReason.clear": "Разговор очищен",
  "session.endReason.logout": "Пользователь вышел",
  "session.endReason.idle": "Завершена по простою",
  "session.endReason.compact": "Завершена сжатием контекста",
  "session.endReason.unknown": "Неизвестно",
} as const satisfies Record<keyof typeof workSessionEn, string>;
