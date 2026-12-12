/** Messages of work sessions (entities/work-session); every key starts with "session.". */
export const workSessionEn = {
  "session.status.open": "Open",
  "session.status.closed": "Closed",
  "session.status.abandoned": "Abandoned",
  "session.outcome.success": "Succeeded",
  "session.outcome.partial": "Partly done",
  "session.outcome.failed": "Failed",
  "session.outcome.abandoned": "Abandoned",
  "session.outcome.none": "Not stated",
  "session.visibility.private": "Private",
  "session.visibility.project": "Shared with the project",
  "session.endReason.exit": "The harness exited",
  "session.endReason.clear": "The conversation was cleared",
  "session.endReason.logout": "The user logged out",
  "session.endReason.idle": "Ended after being idle",
  "session.endReason.compact": "Ended by a compaction",
  "session.endReason.unknown": "Unknown",
} as const;

type WorkSessionMessages = Record<keyof typeof workSessionEn, string>;

export const workSessionRu = {
  "session.status.open": "Открыта",
  "session.status.closed": "Закрыта",
  "session.status.abandoned": "Брошена",
  "session.outcome.success": "Успешно",
  "session.outcome.partial": "Частично",
  "session.outcome.failed": "Не удалось",
  "session.outcome.abandoned": "Брошена",
  "session.outcome.none": "Не указан",
  "session.visibility.private": "Личная",
  "session.visibility.project": "Видна проекту",
  "session.endReason.exit": "Агент завершился",
  "session.endReason.clear": "Разговор очищен",
  "session.endReason.logout": "Пользователь вышел",
  "session.endReason.idle": "Завершена по простою",
  "session.endReason.compact": "Завершена сжатием контекста",
  "session.endReason.unknown": "Неизвестно",
} as const satisfies WorkSessionMessages;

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
} as const satisfies WorkSessionMessages;
