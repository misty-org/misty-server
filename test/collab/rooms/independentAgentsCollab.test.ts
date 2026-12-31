import { describe, expect, test } from "vitest";
import * as Y from "yjs";
import { presence, states } from "../harness/helpers.js";
import { joinAsAgent } from "../harness/agent.js";
import type { Client } from "../harness/runtime.js";
import { suite } from "../harness/suite.js";
import { onDoc, pause, until } from "../harness/wait.js";

function seesAgent(c: Client, agentId: string): boolean {
  return states(c).some(
    (state) =>
      state.agent === agentId ||
      (typeof state.agent_identity === "object" &&
        state.agent_identity !== null &&
        (state.agent_identity as { id?: string }).id === agentId),
  );
}

function appendSection(
  fragment: Y.XmlFragment,
  id: string,
  heading: string,
  body: string,
  ownerId: string,
  actorId: string,
) {
  const h = new Y.XmlElement("heading");
  h.setAttribute("id", `${id}-heading`);
  h.setAttribute("owner", ownerId);
  h.setAttribute("actor", actorId);
  h.insert(0, [new Y.XmlText(heading)]);

  const p = new Y.XmlElement("paragraph");
  p.setAttribute("id", `${id}-body`);
  p.setAttribute("owner", ownerId);
  p.setAttribute("actor", actorId);
  p.insert(0, [new Y.XmlText(body)]);

  fragment.insert(fragment.length, [h, p]);
}

function sectionMap(doc: Y.Doc): Record<string, { text: string; owner: string | undefined; actor: string | undefined }> {
  const out: Record<string, { text: string; owner: string | undefined; actor: string | undefined }> = {};
  const fragment = doc.getXmlFragment("content");
  for (let i = 0; i < fragment.length; i += 1) {
    const node = fragment.get(i);
    if (node instanceof Y.XmlElement) {
      const id = node.getAttribute("id");
      if (id) {
        out[id] = {
          text: node.toString(),
          owner: node.getAttribute("owner"),
          actor: node.getAttribute("actor"),
        };
      }
    }
  }
  return out;
}

describe("T21: Docs — two independent agents and a human edit the same Release document", () => {
  const s = suite("T21Docs");

  test("Alex's agent, Sam's agent, and Jo edit distinct sections concurrently; canceling Alex's agent leaves Sam's agent and Jo unaffected", async () => {
    const { ada: alex, ben: sam, cyd: jo } = s.world.people;
    const file = await s.world.file(alex);
    const key = s.key("release-doc");

    const alexClient = await s.open(alex, key, { options: { file } });
    const samClient = await s.open(sam, key, { options: { file } });
    const joClient = await s.open(jo, key, { options: { file } });
    await Promise.all([alexClient.room.synced, samClient.room.synced, joClient.room.synced]);

    // Verify server-issued owner identities are distinct and unforgeable.
    expect(alexClient.room.latest?.identity).toMatchObject({ kind: "person", id: alex.id, name: alex.username });
    expect(samClient.room.latest?.identity).toMatchObject({ kind: "person", id: sam.id, name: sam.username });
    expect(joClient.room.latest?.identity).toMatchObject({ kind: "person", id: jo.id, name: jo.username });

    joClient.room.awareness.setLocalStateField("user", { name: "Jo" });

    const alexAgent = joinAsAgent(
      alexClient.room,
      { id: "agent-alex", name: "Alex Release Agent" },
      { scope: (doc) => doc.getXmlFragment("content"), captureTimeout: 0 },
    );
    const samAgent = joinAsAgent(
      samClient.room,
      { id: "agent-sam", name: "Sam Release Agent" },
      { scope: (doc) => doc.getXmlFragment("content"), captureTimeout: 0 },
    );

    // Seed the shared Release document title.
    joClient.doc.transact(() => {
      const title = new Y.XmlElement("heading");
      title.setAttribute("id", "release-title");
      title.setAttribute("owner", jo.id);
      title.setAttribute("actor", jo.id);
      title.insert(0, [new Y.XmlText("Release 2.4")]);
      joClient.doc.getXmlFragment("content").insert(0, [title]);
    });

    await until(
      () =>
        "release-title" in sectionMap(alexAgent.doc) &&
        "release-title" in sectionMap(samAgent.doc),
      [onDoc(alexAgent.doc), onDoc(samAgent.doc)],
      15_000,
      "initial Release title to sync",
    );

    // Concurrent edits to distinct headings/paragraphs by Alex's agent, Sam's agent, and Jo.
    await Promise.all([
      Promise.resolve().then(() => {
        alexAgent.transact((doc) => {
          appendSection(
            doc.getXmlFragment("content"),
            "changelog",
            "Changelog",
            "Live collaborative editing across Spaces.",
            alex.id,
            "agent-alex",
          );
        });
      }),
      Promise.resolve().then(() => {
        samAgent.transact((doc) => {
          appendSection(
            doc.getXmlFragment("content"),
            "rollout",
            "Rollout Plan",
            "Canary 10% -> 50% -> 100% over 48 hours.",
            sam.id,
            "agent-sam",
          );
        });
      }),
      Promise.resolve().then(() => {
        joClient.doc.transact(() => {
          appendSection(
            joClient.doc.getXmlFragment("content"),
            "summary",
            "Executive Summary",
            "Release 2.4 ships multi-agent live collaboration.",
            jo.id,
            jo.id,
          );
        });
      }),
    ]);

    // Presence reflects both independent agents.
    await presence(joClient, () => seesAgent(joClient, "agent-alex") && seesAgent(joClient, "agent-sam"), "both agents visible to Jo");

    // All three participants converge on all sections with per-owner/agent attribution.
    await until(
      () => {
        const expectedKeys = [
          "release-title",
          "changelog-heading",
          "changelog-body",
          "rollout-heading",
          "rollout-body",
          "summary-heading",
          "summary-body",
        ];
        return [alexClient.doc, samClient.doc, joClient.doc].every((doc) => {
          const map = sectionMap(doc);
          return expectedKeys.every((k) => k in map);
        });
      },
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joClient.doc)],
      15_000,
      "all three participants to converge on Release sections",
    );

    const convergedBeforeCancel = sectionMap(joClient.doc);
    expect(convergedBeforeCancel["changelog-body"]).toMatchObject({ owner: alex.id, actor: "agent-alex" });
    expect(convergedBeforeCancel["rollout-body"]).toMatchObject({ owner: sam.id, actor: "agent-sam" });
    expect(convergedBeforeCancel["summary-body"]).toMatchObject({ owner: jo.id, actor: jo.id });
    expect(sectionMap(alexClient.doc)).toEqual(convergedBeforeCancel);
    expect(sectionMap(samClient.doc)).toEqual(convergedBeforeCancel);

    // Cancel / disconnect Alex's agent. Neither Sam's agent nor Jo waits on or is affected by Alex.
    alexAgent.destroy();
    alexClient.close();
    expect(() => alexAgent.transact(() => undefined)).toThrow(/left this room/i);

    await pause(150);
    expect(samClient.closes.items).toEqual([]);
    expect(samClient.problems.items).toEqual([]);
    expect(joClient.closes.items).toEqual([]);
    expect(joClient.problems.items).toEqual([]);

    // Sam's agent and Jo continue editing concurrently while Alex is gone.
    samAgent.transact((doc) => {
      appendSection(
        doc.getXmlFragment("content"),
        "verification",
        "Verification",
        "Automated canary gates passed.",
        sam.id,
        "agent-sam",
      );
    });
    joClient.doc.transact(() => {
      appendSection(
        joClient.doc.getXmlFragment("content"),
        "signoff",
        "Sign-off",
        "Approved by Jo for GA.",
        jo.id,
        jo.id,
      );
    });

    await until(
      () => {
        const samMap = sectionMap(samClient.doc);
        const joMap = sectionMap(joClient.doc);
        return (
          "verification-body" in samMap &&
          "signoff-body" in samMap &&
          "verification-body" in joMap &&
          "signoff-body" in joMap
        );
      },
      [onDoc(samClient.doc), onDoc(joClient.doc)],
      15_000,
      "Sam's agent and Jo to converge after Alex's agent disconnected",
    );

    // Alex's previously accepted edits remain intact alongside Sam's and Jo's new edits.
    const finalJo = sectionMap(joClient.doc);
    expect(finalJo["changelog-body"]).toMatchObject({ owner: alex.id, actor: "agent-alex" });
    expect(finalJo["verification-body"]).toMatchObject({ owner: sam.id, actor: "agent-sam" });
    expect(finalJo["signoff-body"]).toMatchObject({ owner: jo.id, actor: jo.id });
    expect(sectionMap(samClient.doc)).toEqual(finalJo);

    // When Alex reconnects later, Alex converges to the latest Release state.
    const alexRejoined = await s.open(alex, key, { options: { file } });
    await alexRejoined.room.synced;
    await until(
      () => JSON.stringify(sectionMap(alexRejoined.doc)) === JSON.stringify(finalJo),
      [onDoc(alexRejoined.doc)],
      15_000,
      "reconnected Alex to converge with Sam and Jo",
    );

    samAgent.destroy();
  });
});

describe("T22: Slides, Canvas, Whiteboard, and Sheets — concurrent edits, attribution, reconnect, and undo", () => {
  const s = suite("T22Apps");

  test("Slides: concurrent edits, per-actor attribution, reconnect convergence, and scoped agent undo", async () => {
    const { ada: alex, ben: sam, cyd: jo } = s.world.people;
    const file = await s.world.file(alex);
    const key = s.key("slides-deck");

    const alexClient = await s.open(alex, key, { options: { file } });
    const samDoc = new Y.Doc();
    let samClient = await s.open(sam, key, { options: { file }, doc: samDoc });
    const joClient = await s.open(jo, key, { options: { file } });
    await Promise.all([alexClient.room.synced, samClient.room.synced, joClient.room.synced]);

    const alexAgent = joinAsAgent(
      alexClient.room,
      { id: "slides-alex", name: "Alex Slides Agent" },
      { scope: (doc) => doc.getMap("slides"), captureTimeout: 0 },
    );

    // Concurrent edits across slides by Alex's agent, Sam, and Jo.
    alexAgent.transact((doc) => {
      doc.getMap("slides").set("slide-1", { title: "Vision", owner: alex.id, actor: "slides-alex" });
    });
    samDoc.transact(() => {
      samDoc.getMap("slides").set("slide-2", { title: "Metrics", owner: sam.id, actor: sam.id });
    });
    joClient.doc.transact(() => {
      joClient.doc.getMap("slides").set("slide-3", { title: "Timeline", owner: jo.id, actor: jo.id });
    });

    await until(
      () =>
        [alexClient.doc, samDoc, joClient.doc].every(
          (doc) => doc.getMap("slides").size === 3,
        ),
      [onDoc(alexClient.doc), onDoc(samDoc), onDoc(joClient.doc)],
      15_000,
      "Slides initial concurrent edits to converge",
    );

    // Attribution check.
    expect(joClient.doc.getMap("slides").get("slide-1")).toMatchObject({ owner: alex.id, actor: "slides-alex" });
    expect(joClient.doc.getMap("slides").get("slide-2")).toMatchObject({ owner: sam.id, actor: sam.id });
    expect(joClient.doc.getMap("slides").get("slide-3")).toMatchObject({ owner: jo.id, actor: jo.id });

    // Disconnect Sam, edit offline while Alex's agent edits online, then reconnect Sam.
    samClient.close();
    samDoc.transact(() => {
      samDoc.getMap("slides").set("slide-4", { title: "Offline Appendix", owner: sam.id, actor: sam.id });
    });
    alexAgent.transact((doc) => {
      doc.getMap("slides").set("slide-5", { title: "Draft Slide To Undo", owner: alex.id, actor: "slides-alex" });
    });

    samClient = await s.open(sam, key, { options: { file }, doc: samDoc });
    await samClient.room.synced;
    await until(
      () =>
        [alexClient.doc, samDoc, joClient.doc].every(
          (doc) => doc.getMap("slides").size === 5,
        ),
      [onDoc(alexClient.doc), onDoc(samDoc), onDoc(joClient.doc)],
      15_000,
      "Slides reconnect convergence",
    );

    // Scoped undo: Alex's agent undoes ONLY slide-5; Sam's offline slide-4 and Jo's slide-3 survive.
    expect(alexAgent.undo()).toBe(true);
    await until(
      () =>
        [alexClient.doc, samDoc, joClient.doc].every(
          (doc) => !doc.getMap("slides").has("slide-5") && doc.getMap("slides").has("slide-4") && doc.getMap("slides").has("slide-3"),
        ),
      [onDoc(alexClient.doc), onDoc(samDoc), onDoc(joClient.doc)],
      15_000,
      "Slides scoped undo convergence",
    );

    alexAgent.destroy();
  });

  test("Canvas: concurrent edits, per-actor attribution, reconnect convergence, and scoped agent undo", async () => {
    const { ada: alex, ben: sam, cyd: jo } = s.world.people;
    const file = await s.world.file(alex);
    const key = s.key("canvas-roadmap");

    const alexClient = await s.open(alex, key, { options: { file } });
    const samClient = await s.open(sam, key, { options: { file } });
    const joDoc = new Y.Doc();
    let joClient = await s.open(jo, key, { options: { file }, doc: joDoc });
    await Promise.all([alexClient.room.synced, samClient.room.synced, joClient.room.synced]);

    const samAgent = joinAsAgent(
      samClient.room,
      { id: "canvas-sam", name: "Sam Canvas Agent" },
      { scope: (doc) => [doc.getMap("blocks"), doc.getMap("boards")], captureTimeout: 0 },
    );

    alexClient.doc.transact(() => {
      alexClient.doc.getMap("blocks").set("b1", { markdown: "# Roadmap", owner: alex.id, actor: alex.id });
    });
    samAgent.transact((doc) => {
      doc.getMap("boards").set("shape-1", { kind: "card", label: "Q3 Goals", owner: sam.id, actor: "canvas-sam" });
    });
    joDoc.transact(() => {
      joDoc.getMap("blocks").set("b2", { markdown: "## Risks", owner: jo.id, actor: jo.id });
    });

    await until(
      () =>
        [alexClient.doc, samClient.doc, joDoc].every(
          (doc) => doc.getMap("blocks").size === 2 && doc.getMap("boards").size === 1,
        ),
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joDoc)],
      15_000,
      "Canvas initial concurrent edits to converge",
    );

    expect(alexClient.doc.getMap("boards").get("shape-1")).toMatchObject({ owner: sam.id, actor: "canvas-sam" });
    expect(alexClient.doc.getMap("blocks").get("b2")).toMatchObject({ owner: jo.id, actor: jo.id });

    // Disconnect Jo, edit offline while Sam's agent adds a temporary shape, then reconnect Jo.
    joClient.close();
    joDoc.transact(() => {
      joDoc.getMap("blocks").set("b3", { markdown: "## Offline Notes", owner: jo.id, actor: jo.id });
    });
    samAgent.transact((doc) => {
      doc.getMap("boards").set("shape-temp", { kind: "sticky", label: "Revert Me", owner: sam.id, actor: "canvas-sam" });
    });

    joClient = await s.open(jo, key, { options: { file }, doc: joDoc });
    await joClient.room.synced;
    await until(
      () =>
        [alexClient.doc, samClient.doc, joDoc].every(
          (doc) => doc.getMap("blocks").size === 3 && doc.getMap("boards").size === 2,
        ),
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joDoc)],
      15_000,
      "Canvas reconnect convergence",
    );

    // Scoped undo: Sam's agent undoes ONLY shape-temp; Jo's offline block b3 and Alex's b1 stay.
    expect(samAgent.undo()).toBe(true);
    await until(
      () =>
        [alexClient.doc, samClient.doc, joDoc].every(
          (doc) => !doc.getMap("boards").has("shape-temp") && doc.getMap("blocks").has("b3") && doc.getMap("boards").has("shape-1"),
        ),
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joDoc)],
      15_000,
      "Canvas scoped undo convergence",
    );

    samAgent.destroy();
  });

  test("Whiteboard: concurrent edits, per-actor attribution, reconnect convergence, and scoped agent undo", async () => {
    const { ada: alex, ben: sam, cyd: jo } = s.world.people;
    const file = await s.world.file(alex);
    const key = s.key("whiteboard-arch");

    const alexClient = await s.open(alex, key, { options: { file } });
    const samDoc = new Y.Doc();
    let samClient = await s.open(sam, key, { options: { file }, doc: samDoc });
    const joClient = await s.open(jo, key, { options: { file } });
    await Promise.all([alexClient.room.synced, samClient.room.synced, joClient.room.synced]);

    const alexAgent = joinAsAgent(
      alexClient.room,
      { id: "wb-alex", name: "Alex Whiteboard Agent" },
      { scope: (doc) => doc.getMap("elements"), captureTimeout: 0 },
    );

    alexAgent.transact((doc) => {
      doc.getMap("elements").set("el-gateway", { type: "rectangle", text: "API Gateway", owner: alex.id, actor: "wb-alex" });
    });
    samDoc.transact(() => {
      samDoc.getMap("elements").set("el-db", { type: "ellipse", text: "Postgres", owner: sam.id, actor: sam.id });
    });
    joClient.doc.transact(() => {
      joClient.doc.getMap("elements").set("el-arrow", { type: "arrow", from: "el-gateway", to: "el-db", owner: jo.id, actor: jo.id });
    });

    await until(
      () =>
        [alexClient.doc, samDoc, joClient.doc].every(
          (doc) => doc.getMap("elements").size === 3,
        ),
      [onDoc(alexClient.doc), onDoc(samDoc), onDoc(joClient.doc)],
      15_000,
      "Whiteboard initial concurrent edits to converge",
    );

    expect(joClient.doc.getMap("elements").get("el-gateway")).toMatchObject({ owner: alex.id, actor: "wb-alex" });
    expect(joClient.doc.getMap("elements").get("el-db")).toMatchObject({ owner: sam.id, actor: sam.id });

    // Disconnect Sam, add offline diagram element, reconnect Sam; Alex's agent adds a temporary element.
    samClient.close();
    samDoc.transact(() => {
      samDoc.getMap("elements").set("el-cache", { type: "rectangle", text: "Redis", owner: sam.id, actor: sam.id });
    });
    alexAgent.transact((doc) => {
      doc.getMap("elements").set("el-scratch", { type: "text", text: "Scratchpad", owner: alex.id, actor: "wb-alex" });
    });

    samClient = await s.open(sam, key, { options: { file }, doc: samDoc });
    await samClient.room.synced;
    await until(
      () =>
        [alexClient.doc, samDoc, joClient.doc].every(
          (doc) => doc.getMap("elements").size === 5,
        ),
      [onDoc(alexClient.doc), onDoc(samDoc), onDoc(joClient.doc)],
      15_000,
      "Whiteboard reconnect convergence",
    );

    // Scoped undo: Alex's agent removes only el-scratch.
    expect(alexAgent.undo()).toBe(true);
    await until(
      () =>
        [alexClient.doc, samDoc, joClient.doc].every(
          (doc) => !doc.getMap("elements").has("el-scratch") && doc.getMap("elements").has("el-cache") && doc.getMap("elements").has("el-gateway"),
        ),
      [onDoc(alexClient.doc), onDoc(samDoc), onDoc(joClient.doc)],
      15_000,
      "Whiteboard scoped undo convergence",
    );

    alexAgent.destroy();
  });

  test("Sheets: concurrent edits, per-actor attribution, reconnect convergence, and scoped agent undo", async () => {
    const { ada: alex, ben: sam, cyd: jo } = s.world.people;
    const file = await s.world.file(alex);
    const key = s.key("sheets-budget");

    const alexClient = await s.open(alex, key, { options: { file } });
    const samClient = await s.open(sam, key, { options: { file } });
    const joDoc = new Y.Doc();
    let joClient = await s.open(jo, key, { options: { file }, doc: joDoc });
    await Promise.all([alexClient.room.synced, samClient.room.synced, joClient.room.synced]);

    const samAgent = joinAsAgent(
      samClient.room,
      { id: "sheets-sam", name: "Sam Sheets Agent" },
      { scope: (doc) => doc.getMap("cells"), captureTimeout: 0 },
    );

    alexClient.doc.transact(() => {
      alexClient.doc.getMap("cells").set("A1", { value: "Compute", owner: alex.id, actor: alex.id });
    });
    samAgent.transact((doc) => {
      doc.getMap("cells").set("B1", { formula: "=SUM(B2:B5)", value: 4200, owner: sam.id, actor: "sheets-sam" });
    });
    joDoc.transact(() => {
      joDoc.getMap("cells").set("C1", { value: "Approved", owner: jo.id, actor: jo.id });
    });

    await until(
      () =>
        [alexClient.doc, samClient.doc, joDoc].every(
          (doc) => doc.getMap("cells").size === 3,
        ),
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joDoc)],
      15_000,
      "Sheets initial concurrent edits to converge",
    );

    expect(alexClient.doc.getMap("cells").get("B1")).toMatchObject({ owner: sam.id, actor: "sheets-sam" });
    expect(alexClient.doc.getMap("cells").get("C1")).toMatchObject({ owner: jo.id, actor: jo.id });

    // Disconnect Jo, edit cell D1 offline, while Sam's agent writes temporary cell E1; reconnect Jo.
    joClient.close();
    joDoc.transact(() => {
      joDoc.getMap("cells").set("D1", { value: "Q4 Lock", owner: jo.id, actor: jo.id });
    });
    samAgent.transact((doc) => {
      doc.getMap("cells").set("E1", { value: 999999, owner: sam.id, actor: "sheets-sam" });
    });

    joClient = await s.open(jo, key, { options: { file }, doc: joDoc });
    await joClient.room.synced;
    await until(
      () =>
        [alexClient.doc, samClient.doc, joDoc].every(
          (doc) => doc.getMap("cells").size === 5,
        ),
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joDoc)],
      15_000,
      "Sheets reconnect convergence",
    );

    // Scoped undo: Sam's agent undoes ONLY E1; Jo's offline D1 and Sam's earlier B1 stay intact.
    expect(samAgent.undo()).toBe(true);
    await until(
      () =>
        [alexClient.doc, samClient.doc, joDoc].every(
          (doc) => !doc.getMap("cells").has("E1") && doc.getMap("cells").has("D1") && doc.getMap("cells").has("B1"),
        ),
      [onDoc(alexClient.doc), onDoc(samClient.doc), onDoc(joDoc)],
      15_000,
      "Sheets scoped undo convergence",
    );

    samAgent.destroy();
  });
});
