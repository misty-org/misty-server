import * as Y from "yjs";
import {
  openRoomClient,
  webSocketTransport,
  type TokenSource,
  type Transport,
  type TransportConnection,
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
  messages: Recorder<Record<string, unknown>>;
  send(message: Record<string, unknown>): void;
}

export function transportFor(url: string, token: TokenLike): Watched {
  const live = webSocketTransport({ url, token: sourceOf(token) });
  const closes = new Recorder<Closes>();
  const opens = new Recorder<string>();
  const frames = new Recorder<string>();
  const messages = new Recorder<Record<string, unknown>>();
  let connection: TransportConnection | undefined;
  const transport: Transport = {
    open(request, events) {
      connection = live.open(request, {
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
          messages.push(message);
        },
        closed(code, reason) {
          closes.push({ code, reason });
          events.closed(code, reason);
        },
      });
      return connection;
    },
  };
  return { transport, closes, opens, frames, messages, send: (message) => connection?.sendText(message) };
}

export interface Client {
  room: RoomClient;
  doc: Y.Doc;
  messages: Recorder<Record<string, unknown>>;
  closes: Recorder<Closes>;
  opens: Recorder<string>;
  frames: Recorder<string>;
  problems: Recorder<{ code: string; message: string }>;
  /** Sends the server a message of a room option, for the ones the app has no client for. */
  send(message: Record<string, unknown>): void;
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
  const problems = new Recorder<{ code: string; message: string }>();
  room.onProblem((problem) => problems.push({ code: problem.code, message: problem.message }));
  return {
    room,
    doc: room.doc,
    messages: watched.messages,
    closes: watched.closes,
    opens: watched.opens,
    frames: watched.frames,
    problems,
    send: watched.send,
    close: () => room.close(),
  };
}
