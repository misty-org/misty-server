import type { FileEntry, FileStore, FileStoreChange } from "./sdk.js";
import type { Person } from "./global_setup.js";
import { artifactChanges, ORIGINAL, sha256, type Artifact, type World } from "./world.js";

export interface ArtifactStore extends FileStore {
  known(text: string): void;
  push(artifact: Artifact): void;
  writes: { text: string; base: number }[];
  close(): void;
}

export const entryOf = (artifact: Artifact): FileEntry => ({
  id: artifact.id,
  path: `/${artifact.name}`,
  name: artifact.name,
  kind: "file",
  size: artifact.size,
  mtime_ms: artifact.updated_ms,
  state: "downloaded",
  version: artifact.revision,
  content_version: artifact.revision,
  sha: artifact.sha256,
});

export function artifactStore(world: World, person: Person, shared?: Map<string, Uint8Array>): ArtifactStore {
  const contents = shared ?? new Map<string, Uint8Array>();
  const listeners = new Set<(change: FileStoreChange) => void>();
  const writes: { text: string; base: number }[] = [];
  const known = (text: string) => contents.set(sha256(text), new TextEncoder().encode(text));
  known(ORIGINAL);
  const tell = (change: FileStoreChange) => {
    for (const listener of [...listeners]) listener(change);
  };
  const push = (artifact: Artifact) => tell({ items: [entryOf(artifact)] });
  const stopping = artifactChanges(world.space, (artifactId, deleted) => {
    if (deleted) {
      tell({ items: [], removed: [artifactId] });
      return;
    }
    void world.artifact(artifactId).then(push, () => undefined);
  });
  return {
    writes,
    known,
    push,
    close() {
      void stopping.then((stop) => stop());
      listeners.clear();
    },
    async entry(fileId) {
      try {
        return entryOf(await world.artifact(fileId));
      } catch {
        return null;
      }
    },
    async read(entry) {
      const artifact = await world.artifact(entry.id);
      const bytes = contents.get(artifact.sha256);
      if (!bytes) throw new Error(`the test store doesn't hold the bytes of ${artifact.name} (${artifact.sha256})`);
      return bytes.slice().buffer;
    },
    async write(entry, data, base) {
      const text = new TextDecoder().decode(data);
      writes.push({ text, base });
      known(text);
      return entryOf(await world.write(entry.id, text, person));
    },
    async copy(entry, _name, data) {
      const text = new TextDecoder().decode(data);
      known(text);
      const kept = await world.keep(entry.id, text, person);
      return { ...entryOf(kept.artifact), name: kept.name, path: `/${kept.name}` };
    },
    watch(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    async versions(fileId) {
      const artifact = await world.artifact(fileId);
      return { version: artifact.revision, content_version: artifact.revision };
    },
  };
}
