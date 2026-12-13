import type { userEn } from "../user";

export const userZh = {
  "user.role.unknown": "未知角色",
  "user.authSource.local": "密码",
  "user.authSource.oidc": "单点登录 (OIDC)",
  "user.authSource.unknown": "未知",
  "user.disabled": "已停用",
  "user.disabledSince": "自 {at} 起停用",
  "user.state.enabled": "已启用",
  "user.state.disabled": "已停用",
} as const satisfies Record<keyof typeof userEn, string>;
