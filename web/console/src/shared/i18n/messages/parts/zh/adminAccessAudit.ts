import type { adminAccessAuditEn } from "../adminAccessAudit";

export const adminAccessAuditZh = {
  "adminAccessAudit.title": "读取审计",
  "adminAccessAudit.description": "服务器记录的管理员对用户私有数据的每一次读取。",
  "adminAccessAudit.explainer": "打开此页面本身不会被记录，页面也不会打开所列的任何条目。每位用户可在“谁查看了我的数据”页面查看对自己数据的读取。",
  "adminAccessAudit.filters": "读取审计筛选",
  "adminAccessAudit.filter.reader": "读取者",
  "adminAccessAudit.filter.owner": "所有者",
  "adminAccessAudit.filter.anyone": "任何人",
  "adminAccessAudit.filter.kind": "内容",
  "adminAccessAudit.filter.anyKind": "任意内容",
  "adminAccessAudit.usersUnavailable": "无法读取用户列表：读取者和所有者筛选中没有名称可选。",
  "adminAccessAudit.caption": "私有数据读取记录，最新的在前",
  "adminAccessAudit.column.reader": "读取者",
  "adminAccessAudit.column.owner": "所有者",
  "adminAccessAudit.removed": "账户 {id}（已删除）",
  "adminAccessAudit.empty": "没有管理员读取过私有数据",
  "adminAccessAudit.emptyFiltered": "没有符合筛选条件的读取记录",
} as const satisfies Record<keyof typeof adminAccessAuditEn, string>;
