import type { workSessionEn } from "../workSession";

export const workSessionZh = {
  "session.status.open": "进行中",
  "session.status.closed": "已关闭",
  "session.status.abandoned": "已放弃",
  "session.outcome.success": "成功",
  "session.outcome.partial": "部分完成",
  "session.outcome.failed": "失败",
  "session.outcome.abandoned": "已放弃",
  "session.outcome.none": "未说明",
  "session.visibility.private": "私有",
  "session.visibility.project": "项目内共享",
  "session.endReason.exit": "工具已退出",
  "session.endReason.clear": "对话已清除",
  "session.endReason.logout": "用户已登出",
  "session.endReason.idle": "因空闲而结束",
  "session.endReason.compact": "因上下文压缩而结束",
  "session.endReason.unknown": "未知",
} as const satisfies Record<keyof typeof workSessionEn, string>;
