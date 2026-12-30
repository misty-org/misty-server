import { describe, expect, test } from "vitest";
import * as Y from "yjs";
import type { Person } from "../harness/global_setup.js";
import { editRichText, richTextOf, seeded, startRichText } from "../harness/random_edits.js";
import type { Client } from "../harness/runtime.js";
import { suite } from "../harness/suite.js";
import { onDoc, until } from "../harness/wait.js";

interface Member {
  doc: Y.Doc;
  online(): boolean;
  connect(): Promise<void>;
  disconnect(): void;
}

describe("file rooms converge through the server", () => {
  const s = suite("Converge");

  const member = (person: Person, file: string, key: string): Member => {
    const doc = new Y.Doc();
    let online = false;
    let link: Client | null = null;
    return {
      doc,
      online: () => online,
      async connect() {
        link = await s.open(person, key, { options: { file }, doc });
        await link.room.synced;
        online = true;
      },
      disconnect() {
        online = false;
        link?.close();
        link = null;
      },
    };
  };

  const converged = (members: Member[]) =>
    until(
      () => new Set(members.map((each) => richTextOf(each.doc))).size === 1,
      members.map((each) => onDoc(each.doc)),
      30_000,
      "every member to hold the same document",
    );

  test("people and agents editing rich text at once, one of them dropping off and coming back", async () => {
    const { ada, ben, cyd } = s.world.people;
    const file = await s.world.file();
    const key = s.key("converge");
    const members = [member(ada, file, key), member(ben, file, key), member(cyd, file, key)];
    await members[0]!.connect();
    startRichText(members[0]!.doc);
    await Promise.all(members.slice(1).map((each) => each.connect()));
    await converged(members);

    const random = seeded(2026);
    for (let step = 0; step < 160; step += 1) {
      const each = members[Math.floor(random() * members.length)]!;
      const roll = random();
      if (roll < 0.85) editRichText(each.doc, random);
      else if (each.online() && members.filter((other) => other.online()).length > 1) each.disconnect();
      else if (!each.online()) await each.connect();
      if (random() < 0.3) await new Promise((resolve) => setTimeout(resolve, Math.floor(random() * 20)));
    }
    for (const each of members) if (!each.online()) await each.connect();
    await converged(members);
    expect(richTextOf(members[1]!.doc)).toBe(richTextOf(members[0]!.doc));
    expect(richTextOf(members[0]!.doc)).toContain("<paragraph>");
    for (const each of members) each.disconnect();
  });
});
