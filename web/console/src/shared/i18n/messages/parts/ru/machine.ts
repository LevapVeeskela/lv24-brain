import type { machineEn } from "../machine";

export const machineRu = {
  "machine.status.active": "Активна",
  "machine.status.revoked": "Отозвана",
  "machine.status.unknown": "Неизвестно",
} as const satisfies Record<keyof typeof machineEn, string>;
