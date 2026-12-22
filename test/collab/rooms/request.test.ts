import { describe, expect, test } from "vitest";
import { saved, storedDoc, textIs } from "../harness/helpers.js";
import { direct } from "../harness/runtime.js";
import { suite } from "../harness/suite.js";

describe("one-shot reads and changes beside live rooms", () => {
  const s = suite("Requests");

  const as = async (person = s.world.people.ada) =>
    direct({ url: s.instance.url, space: s.world.space, token: (await s.world.token(person)).token });

  test("a room that was never opened reads as nothing", async () => {
    const misty = await as();
    expect(await misty.read(s.key("never"))).toBeNull();
    expect(await misty.readJson(s.key("never"))).toBeNull();
  });

  test("a change makes the room with its options, saves before answering, and reaches the people in it", async () => {
    const { ada, ben } = s.world.people;
    const key = s.key("change");
    const misty = await as(ada);
    await misty.change(key, (doc) => doc.getText("title").insert(0, "Q4 "), { history: true });
    const live = await s.open(ben, key, { options: { history: true } });
    await live.room.synced;
    await textIs(live, "title", "Q4 ");
    expect(live.room.latest?.options).toMatchObject({ history: true });
    const roomId = live.room.latest?.room ?? "";
    expect((await storedDoc(roomId))?.getText("title").toString()).toBe("Q4 ");
    await saved(live, () => {
      live.doc.getText("title").insert(3, "plan");
      live.doc.getMap("meta").set("owner", "ben");
      live.doc.getArray("steps").push(["draft"]);
    });
    await textIs(live, "title", "Q4 plan");
    await misty.change(key, (doc) => doc.getText("title").insert(doc.getText("title").length, "!"));
    await textIs(live, "title", "Q4 plan!");
    const read = await misty.read(key);
    expect(read?.getText("title").toString()).toBe("Q4 plan!");
    expect(read?.getMap("meta").get("owner")).toBe("ben");
    const json = await misty.readJson(key);
    expect(json).toMatchObject({ title: "Q4 plan!", meta: { owner: "ben" }, steps: ["draft"] });
    await expect(misty.change(key, (doc) => doc.getText("title").insert(0, "x"), { history: false })).rejects.toMatchObject({
      code: "conflict",
    });
  });

  test("a change past 8 MiB is refused as too large and nothing of it is kept", async () => {
    const misty = await as();
    const key = s.key("too-large");
    await misty.change(key, (doc) => doc.getText("content").insert(0, "small"));
    await expect(misty.change(key, (doc) => doc.getText("content").insert(0, "x".repeat(9 * 1024 * 1024)))).rejects.toMatchObject({
      code: "too_large",
    });
    const json = await misty.readJson(key);
    expect(json?.content).toBe("small");
  });

  test("someone outside the Space can neither read nor change its rooms", async () => {
    const { eve } = s.world.people;
    const outsider = await as(eve);
    await expect(outsider.read(s.key("outside"))).rejects.toMatchObject({ code: "permission_denied" });
    await expect(outsider.change(s.key("outside"), (doc) => doc.getText("t").insert(0, "x"))).rejects.toMatchObject({
      code: "permission_denied",
    });
  });
});
