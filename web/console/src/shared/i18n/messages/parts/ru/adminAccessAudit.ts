import type { adminAccessAuditEn } from "../adminAccessAudit";

export const adminAccessAuditRu = {
  "adminAccessAudit.title": "Аудит чтения",
  "adminAccessAudit.description": "Все чтения личных данных пользователей администраторами, как их записал сервер.",
  "adminAccessAudit.explainer": "Открытие этой страницы само не записывается, и она не открывает ни одной из перечисленных записей. Каждый пользователь видит чтения своих данных на странице «Кто смотрел мои данные».",
  "adminAccessAudit.filters": "Фильтры аудита чтения",
  "adminAccessAudit.filter.reader": "Кто читал",
  "adminAccessAudit.filter.owner": "Чьи данные",
  "adminAccessAudit.filter.anyone": "Любой",
  "adminAccessAudit.filter.kind": "Что",
  "adminAccessAudit.filter.anyKind": "Что угодно",
  "adminAccessAudit.usersUnavailable": "Не удалось прочитать список пользователей: в фильтрах «Кто читал» и «Чьи данные» нет имён.",
  "adminAccessAudit.caption": "Чтения личных данных, новые сверху",
  "adminAccessAudit.column.reader": "Кто читал",
  "adminAccessAudit.column.owner": "Чьи данные",
  "adminAccessAudit.removed": "Учётная запись {id} (удалена)",
  "adminAccessAudit.empty": "Администраторы не читали личных данных",
  "adminAccessAudit.emptyFiltered": "Под фильтры не подходит ни одно чтение",
} as const satisfies Record<keyof typeof adminAccessAuditEn, string>;
