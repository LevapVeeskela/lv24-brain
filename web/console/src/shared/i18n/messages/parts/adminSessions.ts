/** Messages of /admin/sessions; every key starts with "adminSessions.". */
export const adminSessionsEn = {
  "adminSessions.title": "All sessions",
  "adminSessions.description": "Every user’s work sessions. Choose a user to see only theirs.",
  "adminSessions.filter.user": "User",
  "adminSessions.filter.anyUser": "Every user",
  "adminSessions.filter.usersUnavailable": "The user list could not be read; sessions are still listed, with user ids instead of names.",
} as const;

type AdminSessionsMessages = Record<keyof typeof adminSessionsEn, string>;

export const adminSessionsRu = {
  "adminSessions.title": "Все сессии",
  "adminSessions.description": "Рабочие сессии всех пользователей. Выберите пользователя, чтобы видеть только его сессии.",
  "adminSessions.filter.user": "Пользователь",
  "adminSessions.filter.anyUser": "Все пользователи",
  "adminSessions.filter.usersUnavailable": "Не удалось прочитать список пользователей; сессии всё равно показаны, с идентификаторами вместо имён.",
} as const satisfies AdminSessionsMessages;

export const adminSessionsZh = {
  "adminSessions.title": "所有会话",
  "adminSessions.description": "所有用户的工作会话。选择一个用户即可只看其会话。",
  "adminSessions.filter.user": "用户",
  "adminSessions.filter.anyUser": "所有用户",
  "adminSessions.filter.usersUnavailable": "无法读取用户列表；会话仍会列出，但显示用户 ID 而非名称。",
} as const satisfies AdminSessionsMessages;
