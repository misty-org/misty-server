import * as Y from "yjs";
import type { Client } from "./runtime.js";

const MIRRORED = Symbol("mirrored");

export interface Agent {
  doc: Y.Doc;
  transact(work: (doc: Y.Doc) => void): void;
  undo(): boolean;
  destroy(): void;
}

/** An agent that edits through its owner's connection, in a copy of the document with an undo of its own. */
export function joinAsAgent(
  room: Client["room"],
  agent: { id: string; name: string },
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  options: { scope: (doc: Y.Doc) => Y.AbstractType<any> | Y.AbstractType<any>[]; captureTimeout: number },
): Agent {
  const main = room.doc;
  const doc = new Y.Doc({ gc: main.gc });
  const origin = { agent: agent.id };
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(main), MIRRORED);
  const fromMain = (update: Uint8Array, from: unknown) => {
    if (from !== origin) Y.applyUpdate(doc, update, MIRRORED);
  };
  const toMain = (update: Uint8Array, from: unknown) => {
    if (from !== MIRRORED) Y.applyUpdate(main, update, origin);
  };
  main.on("update", fromMain);
  doc.on("update", toMain);
  const undoing = new Y.UndoManager(options.scope(doc), {
    trackedOrigins: new Set([origin]),
    captureTimeout: options.captureTimeout,
  });
  room.awareness.setLocalStateField("agent", agent.id);
  room.awareness.setLocalStateField("agent_identity", agent);
  let left = false;
  return {
    doc,
    transact(work) {
      if (left) throw new Error(`${agent.name} has left this room.`);
      doc.transact(() => work(doc), origin);
    },
    undo: () => undoing.undo() !== null,
    destroy() {
      left = true;
      room.awareness.setLocalStateField("agent", null);
      room.awareness.setLocalStateField("agent_identity", null);
      undoing.destroy();
      main.off("update", fromMain);
      doc.off("update", toMain);
      doc.destroy();
    },
  };
}
