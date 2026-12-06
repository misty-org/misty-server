import { describe, expect, test } from "vitest";
import type { Person } from "../harness/global_setup.js";
import { CLOSE_CODES, transportFor, type RoomOpened, type RoomWireOptions } from "../harness/sdk.js";
import { suite } from "../harness/suite.js";
import { Recorder, until } from "../harness/wait.js";
import { database, world, type World } from "../harness/world.js";

const sealed = (epoch: number, body: string) =>
  Buffer.concat([Buffer.from("MSY1"), Buffer.from([0, 0, 0, 0, 0, 0, 0, epoch]), Buffer.from(body)]).toString("base64");

interface Link {
  texts: Recorder<Record<string, unknown>>;
  closes: Recorder<{ code: number; reason: string }>;
  opened(): RoomOpened | null;
  send(message: Record<string, unknown>): void;
  next(type: string, after?: number): Promise<Record<string, unknown>>;
  close(): void;
}

describe("sealed rooms over artifacts", () => {
  const s = suite("websocket", "Sealed");
  const links: Link[] = [];

  const link = async (person: Person, file: string, on: World = s.world): Promise<Link> => {
    const { token } = await on.token(person);
    const watched = transportFor("websocket", s.instance.url, token);
    const texts = new Recorder<Record<string, unknown>>();
    let said: RoomOpened | null = null;
    const options = { file, project: on.project, sealed: true } as unknown as RoomWireOptions;
    const conn = watched.transport.open(
      { space: on.space, key: `sealed:${file}`, options },
      {
        opened(opened) {
          said = opened;
        },
        binary() {
          texts.push({ type: "binary" });
        },
        text(message) {
          texts.push(message);
        },
        closed() {},
      },
    );
    const made: Link = {
      texts,
      closes: watched.closes,
      opened: () => said,
      send: (message) => conn.sendText(message),
      async next(type, after = 0) {
        await until(() => texts.items.slice(after).some((message) => message.type === type), [texts.source], 15_000, type);
        return texts.items.slice(after).find((message) => message.type === type) as Record<string, unknown>;
      },
      close: () => conn.close(),
    };
    links.push(made);
    return made;
  };

  const synced = async (each: Link) => {
    await each.next("sealed_synced");
    return each;
  };

  test("members relay each sealed update byte for byte, and the server keeps it without reading it", async () => {
    const { ada, ben, cyd } = s.world.people;
    const file = await s.world.sealedFile();
    const writer = await synced(await link(ada, file));
    const reader = await synced(await link(ben, file));
    expect(writer.opened()?.role).toBe("edit");
    expect((await writer.next("sealed_writer")).writer).toBe(true);
    expect((await reader.next("sealed_writer")).writer).toBe(false);

    const update = sealed(0, "\u0000an opaque Yjs update");
    const from = reader.texts.items.length;
    writer.send({ type: "sealed_update", sealed: update });
    const ack = await writer.next("sealed_ack");
    const relayed = await reader.next("sealed_update", from);
    expect(relayed.sealed).toBe(update);
    expect(relayed.id).toBe(ack.id);

    const caret = sealed(0, "where ada's caret is");
    writer.send({ type: "sealed_awareness", sealed: caret });
    expect((await reader.next("sealed_awareness")).sealed).toBe(caret);

    const late = await link(cyd, file);
    const batch = await late.next("sealed_updates");
    expect((batch.updates as { sealed: string }[]).map((each) => each.sealed)).toEqual([update]);
    await late.next("sealed_synced");
    expect((await late.next("sealed_awareness")).sealed).toBe(caret);
    expect(late.texts.items.some((message) => message.type === "binary")).toBe(false);

    const room = (
      await database().query(`SELECT id FROM collab_rooms WHERE space_id=$1 AND room_key=$2`, [s.world.space, `sealed:${file}`])
    ).rows[0]?.id as string;
    const kept = await database().query(`SELECT sealed FROM collab_sealed_updates WHERE room_id=$1`, [room]);
    expect(kept.rows.map((row) => (row.sealed as Buffer).toString("base64"))).toEqual([update]);
    expect((await database().query(`SELECT 1 FROM collab_documents WHERE room_id=$1`, [room])).rows).toEqual([]);

    const gone = writer.texts.items.length;
    reader.close();
    expect((await writer.next("sealed_left", gone)).conn).toBe(reader.opened()?.conn);
    for (const each of links.splice(0)) each.close();
  });

  test("someone outside the Space or the Project is refused, and leaving the Project closes the room and retires its key", async () => {
    const own = await world("Sealed removal");
    const { ada, ben, eve } = own.people;
    const file = await own.sealedFile();
    const writer = await synced(await link(ada, file, own));
    const reader = await synced(await link(ben, file, own));

    const stranger = await link(eve, file, own);
    await until(() => stranger.closes.items.length > 0, [stranger.closes.source], 15_000, "the stranger's refusal");
    expect(stranger.closes.items[0]?.code).toBe(CLOSE_CODES.forbidden);
    expect(stranger.texts.items).toEqual([]);

    const from = reader.texts.items.length;
    writer.send({ type: "sealed_update", sealed: sealed(7, "under a key nobody holds yet") });
    expect((await writer.next("error")).code).toBe("epoch_refused");

    await own.leaveProject(ben);
    await until(() => reader.closes.items.length > 0, [reader.closes.source], 15_000, "the removed member's room to close");
    expect(reader.closes.items[0]?.code).toBe(CLOSE_CODES.access_changed);
    expect(reader.texts.items.slice(from).some((message) => message.type === "sealed_update")).toBe(false);

    const again = await link(ben, file, own);
    await until(() => again.closes.items.length > 0, [again.closes.source], 15_000, "the removed member's refusal");
    expect(again.closes.items[0]?.code).toBe(CLOSE_CODES.forbidden);

    const after = writer.texts.items.length;
    writer.send({ type: "sealed_update", sealed: sealed(0, "under the key ben still holds") });
    expect((await writer.next("error", after)).code).toBe("epoch_refused");
    for (const each of links.splice(0)) each.close();
  });
});
