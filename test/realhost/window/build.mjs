// Builds window.ts with the app's own code from a checkout of Misty. What reaches for the native side comes from native.ts.
import { createRequire } from "node:module";
import { join } from "node:path";

const [, , checkout, program] = process.argv;
const { build } = createRequire(join(checkout, "package.json"))("esbuild");
const here = import.meta.dirname;
const at = (path) => [join(checkout, path)];
const native = {
  name: "native",
  setup(to) {
    to.onResolve({ filter: /(spaces\/api\/api|api\/artifacts|\/roomTransport|\/artifactHandoff)$/ }, () => ({ path: join(here, "native.ts") }));
    // misty-ui brings a copy of its own, and a document has to be of the same one everywhere.
    to.onResolve({ filter: /^yjs$/ }, () => ({ path: join(checkout, "node_modules/yjs/dist/yjs.mjs") }));
  },
};

await build({
  entryPoints: [join(here, "window.ts")],
  outfile: program,
  bundle: true,
  format: "esm",
  platform: "node",
  logLevel: "error",
  loader: { ".svg": "empty", ".css": "empty", ".png": "empty" },
  plugins: [native],
  nodePaths: [join(checkout, "node_modules")],
  tsconfigRaw: {
    compilerOptions: {
      jsx: "react-jsx",
      paths: {
        "@features/*": at("desktop/src/features/*"),
        "@shared/*": at("desktop/src/shared/*"),
        "@api/*": at("desktop/src/api/*"),
        "@misty/live": at("sdk/misty-live/src/room/index.ts"),
        "@misty/live/*": at("sdk/misty-live/src/*.ts"),
        "@misty/core/*": at("core/*.ts"),
      },
    },
  },
});
