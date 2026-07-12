import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

import Ajv2020, { type AnySchemaObject, type ErrorObject } from "ajv/dist/2020.js";
import { parse } from "yaml";

const schema = JSON.parse(
  readFileSync(new URL("../deploy/render/render.schema.json", import.meta.url), "utf8"),
) as AnySchemaObject;

const ajv = new Ajv2020({ allErrors: true, strict: true, strictTypes: false });
ajv.addFormat("uri", {
  type: "string",
  validate(value: string): boolean {
    try {
      new URL(value);
      return true;
    } catch {
      return false;
    }
  },
});
const validate = ajv.compile(schema);

export type RenderManifestValidation =
  | { valid: true }
  | { valid: false; errors: readonly string[] };

function unknownProperty(error: ErrorObject): string | undefined {
  const property = error.params.additionalProperty ?? error.params.unevaluatedProperty;
  return typeof property === "string" ? property : undefined;
}

function formatSchemaError(error: ErrorObject): string {
  const location = error.instancePath || "/";
  const property = unknownProperty(error);
  const detail = property ? ` (${property})` : "";
  return `${location}: ${error.message ?? error.keyword}${detail}`;
}

export function validateRenderManifest(source: string): RenderManifestValidation {
  let manifest: unknown;
  try {
    manifest = parse(source, { maxAliasCount: 50, uniqueKeys: true });
  } catch (error) {
    const message = error instanceof Error ? error.message : "unknown YAML parse error";
    return { valid: false, errors: [`YAML: ${message}`] };
  }

  if (validate(manifest)) {
    return { valid: true };
  }

  return {
    valid: false,
    errors: (validate.errors ?? []).map(formatSchemaError),
  };
}

function main(manifestPath: string): number {
  let source: string;
  try {
    source = readFileSync(manifestPath, "utf8");
  } catch (error) {
    const message = error instanceof Error ? error.message : "unknown read error";
    console.error(`[render-schema] unable to read ${manifestPath}: ${message}`);
    return 1;
  }

  const result = validateRenderManifest(source);
  if (!result.valid) {
    for (const error of result.errors) {
      console.error(`[render-schema] ${error}`);
    }
    return 1;
  }

  console.log(`[render-schema] ${manifestPath} matches the pinned Render schema`);
  return 0;
}

const executable = process.argv[1];
if (executable && import.meta.url === pathToFileURL(executable).href) {
  process.exitCode = main(process.argv[2] ?? "render.yaml");
}
