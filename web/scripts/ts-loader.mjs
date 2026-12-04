// A loader hook so the Node test runner can resolve the client's extensionless imports.
//
// The browser build uses `moduleResolution: "bundler"`, where `import { x } from "./upload-protocol"`
// resolves without an extension. Node's ESM resolver requires one. Rather than change every import
// to `.ts` (which the Vite build would then carry into the bundle and which is not what the rest of
// the codebase does), the test runner gets a resolve hook that tries the TypeScript extensions.
//
// Node also strips the types itself, so there is no build step and no second toolchain: the tests
// run the same source the browser does.

import { registerHooks } from "node:module";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";

registerHooks({
  resolve(specifier, context, nextResolve) {
    if ((specifier.startsWith("./") || specifier.startsWith("../")) && context.parentURL) {
      for (const suffix of [".ts", ".tsx", "/index.ts", "/index.tsx"]) {
        try {
          const url = new URL(specifier + suffix, context.parentURL);
          if (existsSync(fileURLToPath(url))) return nextResolve(url.href, context);
        } catch {
          /* try the next suffix */
        }
      }
    }
    return nextResolve(specifier, context);
  },
});
