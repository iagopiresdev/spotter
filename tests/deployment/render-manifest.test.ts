import { strict as assert } from "node:assert";
import { readFileSync } from "node:fs";
import test from "node:test";

import { validateRenderManifest } from "../../scripts/validate-render.js";

const manifest = readFileSync(new URL("../../render.yaml", import.meta.url), "utf8");

test("the checked-in Render manifest matches the pinned official schema", () => {
  assert.deepEqual(validateRenderManifest(manifest), { valid: true });
});

test("the Render schema rejects unsupported top-level keys", () => {
  const result = validateRenderManifest(`${manifest}\nunsupportedKey: true\n`);

  assert.equal(result.valid, false);
  if (result.valid) {
    return;
  }
  assert.match(result.errors.join("\n"), /unsupportedKey/);
});
