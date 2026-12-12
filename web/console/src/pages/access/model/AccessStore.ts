import type { ApiClient, components } from "@/shared/api";
import { expectBody } from "@/shared/api";
import { PAGE_SIZE } from "@/shared/config";
import { InvalidAnswerError, OffsetListStore, fieldsOf, itemsOf, numberOf, textOf, timeOf, type Unchecked } from "@/shared/lib";

type RawAccessRow = Unchecked<components["schemas"]["AccessAuditEntry"]>;

/** One row of `GET /v1/access-audit/mine`: someone else's read of the caller's private data. */
export interface AccessRow {
  id: string;
  at: string;
  /** The reader's user id; the grouping key. */
  actorId: string;
  /** The reader's login and display name, resolved when listed; both "" when the account no longer exists. */
  actorLogin: string;
  actorDisplayName: string;
  entityKind: string;
  /** Set when one entity was read; a list read of several has none. */
  entityId: string;
  /** read (one item opened), list (shown in a list), stream (live events), write. */
  action: string;
  route: string;
  reason: string;
  count: number;
}

export function toAccessRow(value: unknown): AccessRow {
  const raw: Partial<RawAccessRow> = fieldsOf(value, () => new InvalidAnswerError("access audit row"));
  const id = textOf(raw.id) || (typeof raw.id === "number" ? String(raw.id) : "");
  if (!id) throw new InvalidAnswerError("access audit row");
  return {
    id, at: timeOf(raw.at), actorId: textOf(raw.actorId), actorLogin: textOf(raw.actorLogin), actorDisplayName: textOf(raw.actorDisplayName),
    entityKind: textOf(raw.entityKind), entityId: textOf(raw.entityId),
    action: textOf(raw.action), route: textOf(raw.route), reason: textOf(raw.reason), count: Math.max(1, numberOf(raw.count)),
  };
}

/** Who looked at the caller's private data, newest first, paged. */
export class AccessStore {
  readonly list: OffsetListStore<AccessRow>;

  constructor(api: ApiClient) {
    this.list = new OffsetListStore<AccessRow>(
      async ({ limit, offset, signal }) => {
        const body = await expectBody(api.GET("/v1/access-audit/mine", { params: { query: { limit, offset } }, signal }));
        return { items: itemsOf(body, () => new InvalidAnswerError("access audit")).map(toAccessRow) };
      },
      { pageSize: PAGE_SIZE, keyOf: (row) => row.id },
    );
  }

  load(): Promise<void> {
    return this.list.load();
  }

  dispose() {
    this.list.dispose();
  }
}
