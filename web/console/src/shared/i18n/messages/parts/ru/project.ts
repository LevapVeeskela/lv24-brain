import type { projectEn } from "../project";

export const projectRu = {
  "project.role.viewer": "Читатель",
  "project.role.member": "Участник",
  "project.role.maintainer": "Сопровождающий",
  "project.role.unknown": "Неизвестная роль",
} as const satisfies Record<keyof typeof projectEn, string>;
