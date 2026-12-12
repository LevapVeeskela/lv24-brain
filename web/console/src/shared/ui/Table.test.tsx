import { describe, expect, it } from "vitest";
import { VIEWPORTS, renderStatic, withViewport } from "../lib/testing";
import { Button } from "./Button";
import { Table, tableLayoutFor, type TableColumn } from "./Table";

interface Row { id: string; login: string; role: string }
const rows: Row[] = [{ id: "u1", login: "alice", role: "member" }, { id: "u2", login: "bob", role: "admin" }];
const columns: TableColumn<Row>[] = [
  { id: "login", header: "Login", cell: (row) => row.login, hideInCard: true },
  { id: "role", header: "Role", cell: (row) => row.role },
];
const table = (
  <Table data-testid="users-table" caption="Users" columns={columns} rows={rows} rowKey={(row) => row.id}
    cardTitle={(row) => row.login} actions={(row) => <Button data-testid={`revoke-${row.id}`}>Revoke</Button>} />
);

describe("responsive Table", () => {
  it("chooses cards only under the tablet breakpoint", () => {
    expect(tableLayoutFor("phone")).toBe("cards");
    expect(tableLayoutFor("tablet")).toBe("table");
    expect(tableLayoutFor("desktop")).toBe("table");
  });

  it("renders a table with a header row and an actions column on tablet and desktop", () => {
    for (const width of [VIEWPORTS.tablet, VIEWPORTS.desktop]) {
      const html = withViewport(width, () => renderStatic(table));
      expect(html).toContain('data-layout="table"');
      expect(html).toContain("<caption");
      expect(html).toContain('<th scope="col">Login</th>');
      expect(html).toContain('data-testid="revoke-u2"');
    }
  });

  it("renders label: value cards with actions on a phone", () => {
    const html = withViewport(VIEWPORTS.phone, () => renderStatic(table));
    expect(html).toContain('data-layout="cards"');
    expect(html).not.toContain("<table");
    expect(html).toContain("<dt>Role</dt><dd>admin</dd>");
    expect(html).not.toContain("<dt>Login</dt>");
    expect(html).toContain('<div class="table-card-title">bob</div>');
    expect(html).toContain('data-testid="revoke-u1"');
    expect(html).toContain('data-testid="users-table"');
  });
});
