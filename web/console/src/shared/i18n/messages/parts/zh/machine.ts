import type { machineEn } from "../machine";

export const machineZh = {
  "machine.status.active": "活跃",
  "machine.status.revoked": "已吊销",
  "machine.status.unknown": "未知",
} as const satisfies Record<keyof typeof machineEn, string>;
