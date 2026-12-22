import * as Y from "yjs";
import {
  openRoomClient,
  requestTransport,
  webSocketTransport,
  type TokenSource,
  type Transport,
} from "../../../../misty/packages/runtime/src/index.js";
import type { RoomWireOptions } from "../../../../misty/packages/runtime/src/protocol.js";
import type { RoomClient } from "../../../../misty/packages/runtime/src/room_client.js";
import type { Person } from "./global_setup.js";
import { Recorder } from "./wait.js";

export * from "../../../../misty/packages/runtime/src/index.js";
export type { RoomWireOptions };

export type TokenLike = string | TokenSource;

const sourceOf = (token: TokenLike): TokenSource => (typeof token === "string" ? () => Promise.resolve(token) : token);

export interface Closes {
  code: number;
  reason: string;
}

export interface Watched {
  transport: Transport;
  closes: Recorder<Closes>;
  opens: Recorder<string>;
  frames: Recorder<string>;
}

export function transportFor(url: string, token: TokenLike): Watched {
  const source = sourceOf(token);
  const live = webSocketTransport({ url, token: source });
  const closes = new Recorder<Closes>();
  const opens = new Recorder<string>();
  const frames = new Recorder<string>();
  const transport: Transport = {
    open(request, events) {
      return live.open(request, {
        opened(said) {
          opens.push(request.url ?? url);
          events.opened(said);
        },
        binary(frame) {
          frames.push("binary");
          events.binary(frame);
        },
        text(message) {
          frames.push(typeof message.type === "string" ? message.type : "text");
          events.text(message);
        },
        closed(code, reason) {
          closes.push({ code, reason });
          events.closed(code, reason);
        },
      });
    },
    request: requestTransport({ url, token: source }),
  };
  return { transport, closes, opens, frames };
}

export interface Client {
  room: RoomClient;
  doc: Y.Doc;
  messages: Recorder<Record<string, unknown>>;
  closes: Recorder<Closes>;
  opens: Recorder<string>;
  frames: Recorder<string>;
  problems: Recorder<{ code: string; message: string }>;
  close(): void;
}

export interface ClientOptions {
  url: string;
  space: string;
  key: string;
  token: TokenLike;
  person?: Person;
  options?: RoomWireOptions;
  doc?: Y.Doc;
}

export function client(options: ClientOptions): Client {
  const watched = transportFor(options.url, options.token);
  const room = openRoomClient({
    transport: watched.transport,
    space: options.space,
    key: options.key,
    ...(options.options ? { options: options.options } : {}),
    ...(options.person ? { identity: { user_id: options.person.id, name: options.person.username, tone: null } } : {}),
    ...(options.doc ? { doc: options.doc } : {}),
  });
  const messages = new Recorder<Record<string, unknown>>();
  const problems = new Recorder<{ code: string; message: string }>();
  room.onMessage((message) => messages.push(message));
  room.onProblem((problem) => problems.push({ code: problem.code, message: problem.message }));
  return {
    room,
    doc: room.doc,
    messages,
    closes: watched.closes,
    opens: watched.opens,
    frames: watched.frames,
    problems,
    close: () => room.close(),
  };
}

export interface Direct {
  read(key: string): Promise<Y.Doc | null>;
  readJson(key: string): Promise<Record<string, unknown> | null>;
  change(key: string, edit: (doc: Y.Doc) => void, options?: RoomWireOptions): Promise<void>;
}

/** One-shot reads and changes over HTTP, without joining the room. */
export function direct({ url, space, token }: { url: string; space: string; token: TokenLike }): Direct {
  const requests = requestTransport({ url, token: sourceOf(token) });
  const read = async (key: string) => {
    const update = (await requests.read({ space, key, as: "update" })) as Uint8Array | null;
    if (!update) return null;
    const doc = new Y.Doc();
    Y.applyUpdate(doc, update);
    return doc;
  };
  return {
    read,
    readJson: async (key) => (await requests.read({ space, key, as: "json" })) as Record<string, unknown> | null,
    async change(key, edit, options) {
      const doc = (await read(key)) ?? new Y.Doc();
      const before = Y.encodeStateVector(doc);
      edit(doc);
      await requests.write({ space, key, update: Y.encodeStateAsUpdate(doc, before), ...(options ? { options } : {}) });
    },
  };
}
