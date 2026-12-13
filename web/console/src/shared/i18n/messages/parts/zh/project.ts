import type { projectEn } from "../project";

export const projectZh = {
  "project.role.viewer": "查看者",
  "project.role.member": "成员",
  "project.role.maintainer": "维护者",
  "project.role.unknown": "未知角色",
} as const satisfies Record<keyof typeof projectEn, string>;
