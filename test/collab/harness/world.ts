import { createHash, randomBytes } from "node:crypto";
import pg from "pg";
import { inject } from "vitest";
import type { Person } from "./global_setup.js";
import { Recorder, untilAsync } from "./wait.js";

export interface Artifact {
  id: string;
  space_id: string;
  name: string;
  mime: string;
  sha256: string;
  size: number;
  current_version: number;
  last_version: number;
  revision: number;
  updated_by: string;
  updated_ms: number;
}

export interface ArtifactVersion {
  version: number;
  sha256: string;
  size: number;
  saved_by_user_id: string;
  current: boolean;
}

export interface Token {
  token: string;
  session: string;
  public_session: string;
}

export const ORIGINAL = "original\n";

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
let listener: pg.Client | null = null;
let listening: Promise<void> | null = null;
export const spaceEvents = new Recorder<string>();

function listen(): Promise<void> {
  if (listening) return listening;
  const { owner } = inject("setup");
  const client = new pg.Client({ host: owner.host, port: owner.port, user: owner.user, password: owner.password, database: owner.name });
  listener = client;
  client.on("notification", (message) => spaceEvents.push(message.payload ?? ""));
  listening = client.connect().then(() => client.query("LISTEN misty_space_events")).then(() => undefined);
  return listening;
}

export async function artifactChanges(space: string, changed: (artifactId: string, deleted: boolean) => void): Promise<() => void> {
  await listen();
  let last = Number((await database().query(`SELECT COALESCE(max(id),0) AS id FROM space_events`)).rows[0]?.id ?? 0);
  let reading: Promise<void> = Promise.resolve();
  let stopped = false;
  const stop = spaceEvents.source(() => {
    reading = reading.then(async () => {
      if (stopped || !pool) return;
      const rows = (
        await database().query(
          `SELECT id,entity_id,event_type FROM space_events WHERE id>$1 AND space_id=$2
            AND event_type IN ('artifact.changed','artifact.deleted') ORDER BY id`,
          [last, space],
        )
      ).rows;
      for (const row of rows) {
        last = Math.max(last, Number(row.id));
        if (!stopped && row.entity_id) changed(String(row.entity_id), row.event_type === "artifact.deleted");
      }
    }).catch(() => undefined);
  });
  return () => {
    stopped = true;
    stop();
  };
}

export async function artifactsUntil(check: () => Promise<boolean>, timeoutMs = 20_000, what = "the artifacts") {
  await listen();
  await untilAsync(check, [spaceEvents.source], timeoutMs, what);
}

export function database(): pg.Pool {
  if (pool) return pool;
  const { owner } = inject("setup");
  pool = new pg.Pool({ host: owner.host, port: owner.port, user: owner.user, password: owner.password, database: owner.name, max: 4 });
  return pool;
}

export async function closeDatabase() {
  const was = pool;
  const heard = listener;
  pool = null;
  listener = null;
  listening = null;
  await was?.end();
  await heard?.end();
}

export const sha256 = (text: string | Uint8Array) => createHash("sha256").update(text).digest("hex");

export const unique = (label: string) => `${label}-${randomBytes(5).toString("hex")}`;

export interface Kept {
  artifact: Artifact;
  version: number;
  name: string;
}

export interface World {
  space: string;
  name: string;
  people: Record<"ada" | "ben" | "cyd" | "dee" | "eve", Person>;
  token(person: Person, options?: { session?: string; ttl?: number }): Promise<Token>;
  file(name: string, text?: string, by?: Person): Promise<Artifact>;
  write(artifact: string, text: string, by?: Person): Promise<Artifact>;
  rename(artifact: string, name: string, by?: Person): Promise<Artifact>;
  keep(artifact: string, text: string, by?: Person): Promise<Kept>;
  remove(artifact: string, by?: Person): Promise<void>;
  artifact(id: string): Promise<Artifact>;
  versions(id: string): Promise<ArtifactVersion[]>;
  kept(of: Artifact, text: string): Promise<ArtifactVersion | undefined>;
  setRevision(id: string, revision: number, by?: Person): Promise<void>;
  lockArtifacts(): Promise<() => Promise<void>>;
}

export const keptName = (of: Artifact, version: number) => `${of.name} (version ${version})`;

const ARTIFACT_QUERY = `SELECT a.id,a.space_id,a.name,a.mime,v.sha256,v.byte_size AS size,a.current_version,a.last_version,
  a.revision,a.updated_by,(extract(epoch FROM a.updated_at)*1000)::bigint AS updated_ms
  FROM space_artifacts a JOIN space_artifact_versions v ON v.artifact_id=a.id AND v.version=a.current_version
  WHERE a.id=$1`;

const asArtifact = (row: Record<string, unknown>): Artifact => ({
  ...(row as unknown as Artifact),
  size: Number(row.size),
  current_version: Number(row.current_version),
  last_version: Number(row.last_version),
  revision: Number(row.revision),
  updated_ms: Number(row.updated_ms),
});

export async function world(label = "Runtime"): Promise<World> {
  const { people } = inject("setup");
  const name = unique(label);
  const space = await call<{ id: string }>("/spaces", {
    owner: people.ada.id,
    members: [people.ben.id, people.cyd.id, people.dee.id],
    name,
  });
  const artifact = async (id: string) => {
    const result = await database().query(ARTIFACT_QUERY, [id]);
    if (!result.rows[0]) throw new Error(`no artifact ${id}`);
    return asArtifact(result.rows[0]);
  };
  const versions = async (id: string) => {
    const result = await database().query(
      `SELECT v.version,v.sha256,v.byte_size AS size,v.saved_by_user_id,(v.version=a.current_version) AS current
        FROM space_artifact_versions v JOIN space_artifacts a ON a.id=v.artifact_id
        WHERE v.artifact_id=$1 ORDER BY v.version`,
      [id],
    );
    return result.rows.map(
      (row): ArtifactVersion => ({
        version: Number(row.version),
        sha256: String(row.sha256),
        size: Number(row.size),
        saved_by_user_id: String(row.saved_by_user_id),
        current: row.current === true,
      }),
    );
  };
  return {
    space: space.id,
    name,
    people,
    token: (person, options = {}) =>
      call<Token>("/tokens/person", {
        user: person.id,
        ...(options.session ? { session: options.session } : {}),
        ...(options.ttl ? { ttl_seconds: options.ttl } : {}),
      }),
    async file(fileName, text = ORIGINAL, by = people.ada) {
      const made = await call<{ id: string }>("/files", { user: by.id, space: space.id, name: fileName, text });
      return artifact(made.id);
    },
    async write(id, text, by = people.ada) {
      await call("/files/write", { user: by.id, space: space.id, artifact: id, text });
      return artifact(id);
    },
    async rename(id, newName, by = people.ada) {
      await call("/files/write", { user: by.id, space: space.id, artifact: id, name: newName });
      return artifact(id);
    },
    async keep(id, text, by = people.ada) {
      const said = await call<{ version: number }>("/files/write", { user: by.id, space: space.id, artifact: id, text, keep: true });
      const now = await artifact(id);
      return { artifact: now, version: said.version, name: keptName(now, said.version) };
    },
    async remove(id, by = people.ada) {
      await call("/files/delete", { user: by.id, space: space.id, artifact: id });
    },
    artifact,
    versions,
    async kept(of, text) {
      return (await versions(of.id)).find((version) => !version.current && version.sha256 === sha256(text));
    },
    async setRevision(id, revision, by) {
      await database().query(`UPDATE space_artifacts SET revision=$2,updated_by=COALESCE($3,updated_by) WHERE id=$1`, [
        id,
        revision,
        by?.id ?? null,
      ]);
    },
    async lockArtifacts() {
      const client = await database().connect();
      await client.query("BEGIN");
      await client.query("SET LOCAL lock_timeout = '10s'");
      try {
        await client.query("LOCK TABLE space_artifacts IN ACCESS EXCLUSIVE MODE");
      } catch (error) {
        const held = await database().query(
          `SELECT a.pid,a.state,a.xact_start,left(a.query,120) AS query FROM pg_stat_activity a WHERE a.datname=current_database() AND a.state<>'idle'`,
        );
        await client.query("ROLLBACK").catch(() => undefined);
        client.release();
        throw new Error(`could not lock the artifacts: ${String(error)}\n${JSON.stringify(held.rows, null, 1)}`);
      }
      return async () => {
        await client.query("COMMIT");
        client.release();
      };
    },
  };
}
