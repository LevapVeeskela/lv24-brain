import { describe, expect, it } from "vitest";
import { InvalidAnswerError } from "@/shared/lib";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { listMachines, machineLabel, renameMachine, revokeMachine, toMachine } from "./index";

const raw = { id: "m1", userId: "u-member", name: "laptop", os: "linux", arch: "amd64", engineVersion: "0.33.0", status: "active",
  firstSeen: "2026-12-01T10:00:00Z", lastSeen: "0001-01-01T00:00:00Z", revision: 3 };

describe("machine entity", () => {
  it("parses a machine and treats a zero time as unset", () => {
    const machine = toMachine(raw);
    expect(machine.lastSeen).toBe("");
    expect(machine.revision).toBe(3);
    expect(machineLabel({ id: "m2", name: "" })).toBe("m2");
    expect(() => toMachine({ name: "x" })).toThrow(InvalidAnswerError);
  });

  it("lists with paging and a user id, renames and revokes with the revision", async () => {
    const { api, requests } = fakeApi((request) => {
      if (request.method === "GET") return json(200, { items: [raw] });
      if (request.method === "PATCH") return json(200, { ...raw, name: "desk", revision: 4 });
      return json(200, { ...raw, status: "revoked", revision: 4 });
    });
    await listMachines(api, { limit: 50, offset: 50, userId: "u-member" });
    expect(requests[0]?.query.get("offset")).toBe("50");
    expect(requests[0]?.query.get("userId")).toBe("u-member");
    const machine = toMachine(raw);
    expect((await renameMachine(api, machine, "desk")).name).toBe("desk");
    expect(requests[1]?.body).toEqual({ name: "desk", revision: 3 });
    expect((await revokeMachine(api, machine)).status).toBe("revoked");
    expect(requests[2]?.path).toBe("/v1/machines/m1/revoke");
    expect(requests[2]?.query.get("revision")).toBe("3");
  });
});
