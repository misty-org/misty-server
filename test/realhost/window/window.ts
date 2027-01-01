// One open window of the app with a Note or a board in it, without a screen. Everything about the live file is the app's
// own code. What the app asks its native side for (reading, saving and a ticket) the test answers, one JSON line each.
import { createInterface } from "node:readline";
import * as Y from "yjs";
import { dispatchArtifactEvent } from "@features/spaces/artifacts/artifactEvents";
import { noteCodec } from "@features/spaces/note/noteCodec";
import { noteFragment } from "@features/spaces/note/noteEngine";
import { openJsonRoom } from "@features/spaces/rooms/jsonRoom";
import { whiteboardCodec } from "@features/spaces/whiteboard/whiteboardCodec";
import { ask, hears, tell } from "./native";

const [, , space, file, kind, version] = process.argv as string[];
const codec = kind === "note" ? noteCodec : whiteboardCodec;
const notices: string[] = [];
const opened = await openJsonRoom(space!, file!, kind!, codec, {
  version: Number(version),
  notice: (message) => notices.push(message),
});
const { doc, awareness } = opened.room;

function firstText(node: Y.XmlFragment | Y.XmlElement): Y.XmlText | null {
  for (const child of node.toArray()) {
    if (child instanceof Y.XmlText) return child;
    const inside = child instanceof Y.XmlElement ? firstText(child) : null;
    if (inside) return inside;
  }
  return null;
}

const orders: Record<string, (order: { text: string; at: number }) => unknown> = {
  /** Writes into the first line of a Note, as one key after another. */
  type({ text }) {
    const line = firstText(noteFragment(doc));
    if (!line) return "the Note has no line";
    line.insert(line.length, text);
    return "";
  },
  /** Puts a box on a board. */
  draw({ text, at }) {
    doc.getMap("elements").set(text, { id: text, type: "rectangle", x: at, y: 0, width: 10, height: 10, index: `a${at}`, isDeleted: false });
    return "";
  },
  see() {
    return {
      text: kind === "note" ? String(noteFragment(doc)) : [...doc.getMap("elements").keys()].sort().join(" "),
      ...opened.state(),
      lost: opened.room.lost()?.message ?? "",
      here: awareness.getStates().size,
      notices,
    };
  },
};

createInterface({ input: process.stdin }).on("line", (line) => {
  const said = JSON.parse(line);
  if (said.event) dispatchArtifactEvent(said.event);
  else if (said.order) tell({ done: said.id, said: orders[said.order]!(said) });
  else hears(said);
});
process.stdin.on("end", () => process.exit(0));
void opened.ready.then(() => ask("ready"));
