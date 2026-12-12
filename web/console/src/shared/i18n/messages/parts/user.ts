/** Messages of user accounts (entities/user); every key starts with "user.". */
export const userEn = {
  "user.role.unknown": "Unknown role",
  "user.authSource.local": "Password",
  "user.authSource.oidc": "Single sign-on (OIDC)",
  "user.authSource.unknown": "Unknown",
} as const;

type UserMessages = Record<keyof typeof userEn, string>;

export const userRu = {
  "user.role.unknown": "Неизвестная роль",
  "user.authSource.local": "Пароль",
  "user.authSource.oidc": "Единый вход (OIDC)",
  "user.authSource.unknown": "Неизвестно",
} as const satisfies UserMessages;

export const userZh = {
  "user.role.unknown": "未知角色",
  "user.authSource.local": "密码",
  "user.authSource.oidc": "单点登录 (OIDC)",
  "user.authSource.unknown": "未知",
} as const satisfies UserMessages;
