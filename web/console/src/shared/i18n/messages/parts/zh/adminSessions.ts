import type { adminSessionsEn } from "../adminSessions";

export const adminSessionsZh = {
  "adminSessions.title": "所有会话",
  "adminSessions.description": "所有用户的工作会话。选择一个用户即可只看其会话。",
  "adminSessions.filter.user": "用户",
  "adminSessions.filter.anyUser": "所有用户",
  "adminSessions.filter.usersUnavailable": "无法读取用户列表；会话仍会列出，但显示用户 ID 而非名称。",
} as const satisfies Record<keyof typeof adminSessionsEn, string>;
