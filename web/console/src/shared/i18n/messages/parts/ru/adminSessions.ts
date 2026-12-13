import type { adminSessionsEn } from "../adminSessions";

export const adminSessionsRu = {
  "adminSessions.title": "Все сессии",
  "adminSessions.description": "Рабочие сессии всех пользователей. Выберите пользователя, чтобы видеть только его сессии.",
  "adminSessions.filter.user": "Пользователь",
  "adminSessions.filter.anyUser": "Все пользователи",
  "adminSessions.filter.usersUnavailable": "Не удалось прочитать список пользователей; сессии всё равно показаны, с идентификаторами вместо имён.",
} as const satisfies Record<keyof typeof adminSessionsEn, string>;
