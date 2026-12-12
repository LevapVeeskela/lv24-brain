/** Messages of projects (entities/project); every key starts with "project.". */
export const projectEn = {
  "project.role.viewer": "Viewer",
  "project.role.member": "Member",
  "project.role.maintainer": "Maintainer",
  "project.role.unknown": "Unknown role",
} as const;

type ProjectMessages = Record<keyof typeof projectEn, string>;

export const projectRu = {
  "project.role.viewer": "Читатель",
  "project.role.member": "Участник",
  "project.role.maintainer": "Сопровождающий",
  "project.role.unknown": "Неизвестная роль",
} as const satisfies ProjectMessages;

export const projectZh = {
  "project.role.viewer": "查看者",
  "project.role.member": "成员",
  "project.role.maintainer": "维护者",
  "project.role.unknown": "未知角色",
} as const satisfies ProjectMessages;
