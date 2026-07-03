import { readFile } from "node:fs/promises";
import { z } from "zod";

export const RedactionRuleSchema = z.object({
  name: z.string().min(1),
  pattern: z.string().min(1),
  replacement: z.string(),
  scope: z.array(z.enum(["logs", "events", "metrics"])).min(1),
});

export const RedactionRulesFileSchema = z.object({
  version: z.literal(1),
  rules: z.array(RedactionRuleSchema).min(1),
  never_log_fields: z.array(z.string().min(1)),
});

export type RedactionRule = z.infer<typeof RedactionRuleSchema>;
export type RedactionRulesFile = z.infer<typeof RedactionRulesFileSchema>;

export async function load(path: string): Promise<RedactionRulesFile> {
  const raw = await readFile(path, "utf8");
  const parsed: unknown = JSON.parse(raw);

  return RedactionRulesFileSchema.parse(parsed);
}

// TODO(milestone-0): implement runtime application and test-suite in tests/redaction/apply.test.ts
