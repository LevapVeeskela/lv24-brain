/** Messages of user accounts (entities/user); every key starts with "user.". */
export const userEn = {
  "user.role.unknown": "Unknown role",
  "user.authSource.local": "Password",
  "user.authSource.oidc": "Single sign-on (OIDC)",
  "user.authSource.unknown": "Unknown",
  "user.disabled": "Disabled",
  "user.disabledSince": "Disabled since {at}",
  "user.state.enabled": "Enabled",
  "user.state.disabled": "Disabled",
} as const;

type UserMessages = Record<keyof typeof userEn, string>;

export const userRu = {
  "user.role.unknown": "Неизвестная роль",
  "user.authSource.local": "Пароль",
  "user.authSource.oidc": "Единый вход (OIDC)",
  "user.authSource.unknown": "Неизвестно",
  "user.disabled": "Отключён",
  "user.disabledSince": "Отключён с {at}",
  "user.state.enabled": "Включён",
  "user.state.disabled": "Отключён",
} as const satisfies UserMessages;

export const userZh = {
  "user.role.unknown": "未知角色",
  "user.authSource.local": "密码",
  "user.authSource.oidc": "单点登录 (OIDC)",
  "user.authSource.unknown": "未知",
  "user.disabled": "已停用",
  "user.disabledSince": "自 {at} 起停用",
  "user.state.enabled": "已启用",
  "user.state.disabled": "已停用",
} as const satisfies UserMessages;
