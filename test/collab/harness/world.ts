import { randomBytes } from "node:crypto";
import pg from "pg";
import { inject } from "vitest";
import type { Person } from "./global_setup.js";

export interface Token {
  token: string;
  session: string;
  public_session: string;
}

export async function call<T>(path: string, body: Record<string, unknown>): Promise<T> {
  const response = await fetch(`${inject("setup").fixture}${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const said = (await response.json()) as T & { error?: string };
  if (!response.ok) throw new Error(`${path}: ${said.error ?? response.status}`);
  return said;
}

let pool: pg.Pool | null = null;

export async function closeDatabase() {
  const was = pool;
  pool = null;
  await was?.end();
}

export function database(): pg.Pool {
  if (pool) return pool;
  const { owner } = inject("setup");
  pool = new pg.Pool({ host: owner.host, port: owner.port, user: owner.user, password: owner.password, database: owner.name, max: 4 });
  return pool;
}

export const unique = (label: string) => `${label}-${randomBytes(5).toString("hex")}`;

export interface World {
  space: string;
  project: string;
  name: string;
  people: Record<"ada" | "ben" | "cyd" | "dee" | "eve", Person>;
  token(person: Person, options?: { session?: string; ttl?: number }): Promise<Token>;
  sealedFile(by?: Person): Promise<string>;
  leaveProject(person: Person): Promise<void>;
}

export async function world(label = "Runtime"): Promise<World> {
  const { people } = inject("setup");
  const name = unique(label);
  const space = await call<{ id: string; project: string }>("/spaces", {
    owner: people.ada.id,
    members: [people.ben.id, people.cyd.id, people.dee.id],
    name,
  });
  return {
    space: space.id,
    project: space.project,
    name,
    people,
    token: (person, options = {}) =>
      call<Token>("/tokens/person", {
        user: person.id,
        ...(options.session ? { session: options.session } : {}),
        ...(options.ttl ? { ttl_seconds: options.ttl } : {}),
      }),
    async sealedFile(by = people.ada) {
      return (await call<{ id: string }>("/files/sealed", { user: by.id, space: space.id, project: space.project })).id;
    },
    async leaveProject(person) {
      await call("/projects/remove", { owner: people.ada.id, space: space.id, project: space.project, member: person.id });
    },
  };
}
