import type { userEn } from "../user";

export const userRu = {
  "user.role.unknown": "Неизвестная роль",
  "user.authSource.local": "Пароль",
  "user.authSource.oidc": "Единый вход (OIDC)",
  "user.authSource.unknown": "Неизвестно",
  "user.disabled": "Отключён",
  "user.disabledSince": "Отключён с {at}",
  "user.state.enabled": "Включён",
  "user.state.disabled": "Отключён",
} as const satisfies Record<keyof typeof userEn, string>;
