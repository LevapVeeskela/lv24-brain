/** Messages of the audit of reads (pages/admin/access-audit); every key starts with "adminAccessAudit.". Action, kind and column labels reuse "access.*". */
export const adminAccessAuditEn = {
  "adminAccessAudit.title": "Read audit",
  "adminAccessAudit.description": "Every read of a user's private data by an administrator, as the server recorded it.",
  "adminAccessAudit.explainer": "Opening this page is not itself recorded, and it opens none of the items listed. Each user sees the reads of their own data on their “Who looked at my data” page.",
  "adminAccessAudit.filters": "Read audit filters",
  "adminAccessAudit.filter.reader": "Reader",
  "adminAccessAudit.filter.owner": "Owner",
  "adminAccessAudit.filter.anyone": "Anyone",
  "adminAccessAudit.filter.kind": "What",
  "adminAccessAudit.filter.anyKind": "Anything",
  "adminAccessAudit.usersUnavailable": "The user list could not be read: the reader and owner filters offer no names.",
  "adminAccessAudit.caption": "Reads of private data, newest first",
  "adminAccessAudit.column.reader": "Reader",
  "adminAccessAudit.column.owner": "Owner",
  "adminAccessAudit.removed": "Account {id} (removed)",
  "adminAccessAudit.empty": "No administrator has read private data",
  "adminAccessAudit.emptyFiltered": "No reads match the filters",
} as const;
