// The app's way to its native side and the server, which is the test here.
import { webSocketTransport } from "@misty/live";

Object.assign(globalThis, { window: Object.assign(new EventTarget(), { setTimeout, clearTimeout }) });

const waiting = new Map<number, { resolve(data: string): void; reject(why: Error): void }>();
let asked = 0;

export function tell(line: unknown) {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

export function ask(what: string, more: Record<string, unknown> = {}): Promise<string> {
  asked += 1;
  const id = asked;
  tell({ ask: what, id, ...more });
  return new Promise((resolve, reject) => waiting.set(id, { resolve, reject }));
}

export function hears(said: { id: number; data?: string; error?: string }) {
  const one = waiting.get(said.id);
  waiting.delete(said.id);
  if (said.error) one?.reject(new SpaceRequestError(said.error));
  else one?.resolve(said.data ?? "");
}

export class SpaceRequestError extends Error {
  status = Number.parseInt(this.message, 10);
}

const bytesOf = (base64: string) => new Uint8Array(Buffer.from(base64, "base64"));

export const artifactsAPI = {
  open: async (wire: unknown) => wire,
  bytes: async (_space: string, _id: string, version = 0) => bytesOf(await ask("read", { version })),
  content: async (_space: string, _id: string, version = 0) => new Blob([bytesOf(await ask("read", { version }))]),
  saveVersion: async (_space: string, _id: string, file: Blob) =>
    JSON.parse(await ask("save", { file: Buffer.from(await file.arrayBuffer()).toString("base64") })),
};

export const roomTransport = async () =>
  webSocketTransport({ url: process.env.MISTY_ROOMS!, token: () => ask("ticket") });

export const refreshHandoff = () => undefined;
