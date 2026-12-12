/** Messages of machines (entities/machine); every key starts with "machine.". */
export const machineEn = {
  "machine.status.active": "Active",
  "machine.status.revoked": "Revoked",
  "machine.status.unknown": "Unknown",
} as const;

type MachineMessages = Record<keyof typeof machineEn, string>;

export const machineRu = {
  "machine.status.active": "Активна",
  "machine.status.revoked": "Отозвана",
  "machine.status.unknown": "Неизвестно",
} as const satisfies MachineMessages;

export const machineZh = {
  "machine.status.active": "活跃",
  "machine.status.revoked": "已吊销",
  "machine.status.unknown": "未知",
} as const satisfies MachineMessages;
