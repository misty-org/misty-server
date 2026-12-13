import { describe, expect, test } from "vitest";
import * as Y from "yjs";
import { seeded, type ConvergencePeer, type EditGenerator } from "../../../../misty-sdk/packages/sdk/src/convergence.fixture.js";
import { richTextEdits } from "../../../../misty-sdk/packages/sdk/src/text/tiptap_edits.fixture.js";
import type { Person } from "../harness/global_setup.js";
import type { Client } from "../harness/sdk.js";
import { suite } from "../harness/suite.js";
import { onDoc, until } from "../harness/wait.js";

interface Member {
  peer: ConvergencePeer;
  online(): boolean;
  connect(): Promise<void>;
  disconnect(): void;
}

describe("file rooms converge through the server", () => {
  const s = suite("websocket", "Converge");

  const member = (person: Person, index: number, file: string, key: string): Member => {
    const doc = new Y.Doc();
    const peer: ConvergencePeer = { index, doc, online: false };
    let link: Client | null = null;
    return {
      peer,
      online: () => peer.online,
      async connect() {
        link = await s.open(person, key, { options: { file }, doc });
        await link.room.synced;
        peer.online = true;
      },
      disconnect() {
        peer.online = false;
        link?.close();
        link = null;
      },
    };
  };

  const converged = async (members: Member[], generator: EditGenerator) => {
    await until(
      () => {
        const first = JSON.stringify(generator.snapshot(members[0]!.peer.doc));
        return members.every((each) => JSON.stringify(generator.snapshot(each.peer.doc)) === first);
      },
      members.map((each) => onDoc(each.peer.doc)),
      30_000,
      "every member to hold the same document",
    );
  };

  test("people and agents editing rich text at once, one of them dropping off and coming back", async () => {
    const { ada, ben, cyd } = s.world.people;
    const file = await s.world.file();
    const key = s.key("converge");
    const members = [member(ada, 0, file, key), member(ben, 1, file, key), member(cyd, 2, file, key)];
    await members[0]!.connect();
    richTextEdits.setup?.(members[0]!.peer.doc);
    await Promise.all(members.slice(1).map((each) => each.connect()));
    await converged(members, richTextEdits);

    const random = seeded(2026);
    for (let step = 0; step < 160; step += 1) {
      const each = members[Math.floor(random() * members.length)]!;
      const roll = random();
      if (roll < 0.85) await richTextEdits.edit(each.peer, random);
      else if (each.online() && members.filter((other) => other.online()).length > 1) each.disconnect();
      else if (!each.online()) await each.connect();
      if (random() < 0.3) await new Promise((resolve) => setTimeout(resolve, Math.floor(random() * 20)));
    }
    for (const each of members) if (!each.online()) await each.connect();
    await converged(members, richTextEdits);
    for (const each of members) richTextEdits.check?.(each.peer.doc);
    expect(JSON.stringify(richTextEdits.snapshot(members[1]!.peer.doc))).toBe(
      JSON.stringify(richTextEdits.snapshot(members[0]!.peer.doc)),
    );
    for (const each of members) each.disconnect();
  });
});
