/**
 * Stage 00 governance conformance check.
 *
 * Minimal, per the Stage 00 brief (research PDF pp. 6, 15): it fails when
 *  - a required document is missing,
 *  - a registry does not parse (JSON + schema),
 *  - an ADR lacks a required section,
 *  - a local documentation link is broken,
 *  - a stage is marked accepted without an evidence link.
 *
 * It is NOT the assurance system. The later assurance stage takes the full
 * pipeline over (see ADR-0004 and docs/engineering/README.md).
 */

import { createHash } from "node:crypto";
import type { Dirent } from "node:fs";
import { existsSync } from "node:fs";
import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { z } from "zod";

export type Severity = "error" | "warn";

export interface Finding {
  readonly code: string;
  readonly severity: Severity;
  readonly message: string;
  readonly file?: string;
}

export interface GovernanceResult {
  readonly findings: readonly Finding[];
  readonly errorCount: number;
  readonly warnCount: number;
  readonly ok: boolean;
}

/** Documents that must exist for Stage 00 to be considered structurally complete. */
export const REQUIRED_DOCUMENTS: readonly string[] = [
  "README.md",
  "AGENTS.md",
  "LICENSE",
  "CODEOWNERS",
  ".gitignore",
  ".env.example",
  ".nvmrc",
  "docs/product/product-definition.md",
  "docs/product/glossary.md",
  "docs/product/principles.md",
  "docs/roadmap/ROADMAP-STATUS.md",
  "docs/architecture/charters/stage-charter-template.md",
  "docs/architecture/charters/S00-charter.md",
  "docs/architecture/principles.md",
  "docs/architecture/repository-map.md",
  "docs/architecture/security-privacy-baseline.md",
  "docs/architecture/adr/README.md",
  "docs/registries/README.md",
  "docs/registries/components.json",
  "docs/registries/contracts.json",
  "docs/registries/dependencies.json",
  "docs/engineering/README.md",
  "docs/engineering/workflow.md",
  "docs/engineering/change-control.md",
  "docs/engineering/agent-handbook.md",
  "docs/engineering/acceptance-drills.md",
  "docs/engineering/acceptance-record.md",
  "docs/engineering/traceability.md",
  "docs/engineering/status/README.md",
  "docs/engineering/status/S00.json",
  "docs/research/research-record.md",
  "docs/research/risk-register.md",
];

/** Every governance document must carry these header fields (PDF p. 6). */
export const REQUIRED_HEADER_FIELDS: readonly string[] = ["Status:", "Owner:", "Version:", "Date:"];

/**
 * Raw source uploads reproduced byte-exact (owner-supplied) — they intentionally carry no
 * governance header and must never be edited, because their bytes are the artifact. They are
 * annotated by a companion governance document instead. Keeping this list explicit (rather than
 * excluding all of docs/roadmap/) means any new authored doc still fails if it lacks a header.
 */
export const RAW_SOURCE_FILES: readonly string[] = [
  "docs/roadmap/redesigned-construction-roadmap-source.md",
];

/**
 * Pinned SHA-256 of each raw source upload. The bytes are the artifact; if they drift, the
 * "verbatim" claim is false. Governance enforces this so an over-eager edit can't silently
 * rewrite owner-supplied source content.
 */
export const RAW_SOURCE_SHA256: Readonly<Record<string, string>> = {
  "docs/roadmap/redesigned-construction-roadmap-source.md":
    "983a4c4deba07e89beb4db69c726158f7831c7386ff2c9aeb1ec3de19c37f98d",
};

/** Required section headings for every ADR (PDF p. 5). */
export const REQUIRED_ADR_SECTIONS: readonly string[] = [
  "## Context",
  "## Decision",
  "## Alternatives considered",
  "## Consequences",
  "## Status",
];

const STAGE_STATUS_VALUES = [
  "not-started",
  "in-research",
  "in-design",
  "tests-designed",
  "in-implementation",
  "in-integration",
  "in-verification",
  "accepted",
  "accepted-with-limitations",
] as const;

const ACCEPTED_STATUSES: ReadonlySet<string> = new Set(["accepted", "accepted-with-limitations"]);

const STAGE_REF = z.union([z.string().regex(/^S\d{2}$/), z.literal("UNASSIGNED")]);

const stageStatusSchema = z.object({
  stage: z.string().regex(/^S\d{2}$/),
  status: z.enum(STAGE_STATUS_VALUES),
  evidence: z.array(z.string()),
  updated: z.string().min(1),
});

const componentSchema = z.object({
  id: z.string().min(1),
  name: z.string().min(1),
  // UNASSIGNED is allowed because Stage 00 must not invent which stage owns a
  // responsibility; the roadmap that assigns stages was not supplied.
  owningStage: STAGE_REF,
  responsibility: z.string().min(1),
  dataOwned: z.array(z.string()),
  contractsProvided: z.array(z.string()),
  contractsConsumed: z.array(z.string()),
  mustNotDo: z.array(z.string()),
  status: z.enum(STAGE_STATUS_VALUES),
});

const contractSchema = z.object({
  id: z.string().min(1),
  name: z.string().min(1),
  ownerStage: STAGE_REF,
  version: z.string().min(1),
  purpose: z.string().min(1),
  producers: z.array(z.string()),
  consumers: z.array(z.string()),
  schemaLocation: z.string().nullable(),
  compatibilityPolicy: z.string().min(1),
  status: z.enum(STAGE_STATUS_VALUES),
});

const dependencySchema = z.object({
  name: z.string().min(1),
  kind: z.enum(["library", "service"]),
  reason: z.string().min(1),
  pinnedVersion: z.string().min(1),
  licence: z.string().min(1),
  owningStage: STAGE_REF,
  replacementPlan: z.string().min(1),
});

const registrySchemas: Readonly<Record<string, z.ZodTypeAny>> = {
  "docs/registries/components.json": z.object({ components: z.array(componentSchema) }),
  "docs/registries/contracts.json": z.object({ contracts: z.array(contractSchema) }),
  "docs/registries/dependencies.json": z.object({ dependencies: z.array(dependencySchema) }),
};

async function walk(dir: string, predicate: (name: string) => boolean): Promise<string[]> {
  const SKIP = new Set(["node_modules", ".git", "coverage", "dist", ".openhands"]);
  let entries: Dirent<string>[];
  try {
    entries = await readdir(dir, { withFileTypes: true, encoding: "utf8" });
  } catch {
    return [];
  }
  const out: string[] = [];
  for (const entry of entries) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      if (SKIP.has(entry.name)) continue;
      out.push(...(await walk(full, predicate)));
    } else if (predicate(entry.name)) {
      out.push(full);
    }
  }
  return out;
}

function rel(root: string, abs: string): string {
  return path.relative(root, abs).split(path.sep).join("/");
}

function finding(code: string, severity: Severity, message: string, file?: string): Finding {
  return file === undefined ? { code, severity, message } : { code, severity, message, file };
}

async function checkRequiredDocuments(root: string, out: Finding[]): Promise<void> {
  for (const doc of REQUIRED_DOCUMENTS) {
    if (!existsSync(path.join(root, doc))) {
      out.push(
        finding("required-document-missing", "error", `Required document missing: ${doc}`, doc),
      );
    }
  }
}

async function checkHeaders(root: string, out: Finding[]): Promise<void> {
  const mdFiles = await walk(path.join(root, "docs"), (n) => n.endsWith(".md"));
  for (const abs of mdFiles) {
    const file = rel(root, abs);
    // Raw, byte-exact source uploads (owner-supplied, reproduced verbatim) carry no
    // governance header and must remain unmodified. They are annotated by a companion
    // file and excluded here; every authored governance doc still requires the header.
    if (RAW_SOURCE_FILES.includes(file)) continue;
    const text = await readFile(abs, "utf8");
    const head = text.split("\n").slice(0, 12).join("\n");
    for (const field of REQUIRED_HEADER_FIELDS) {
      if (!head.includes(field)) {
        out.push(
          finding(
            "doc-header-missing",
            "error",
            `Document missing header field "${field}": ${file}`,
            file,
          ),
        );
      }
    }
  }
}

async function checkRegistries(root: string, out: Finding[]): Promise<void> {
  for (const [doc, schema] of Object.entries(registrySchemas)) {
    const abs = path.join(root, doc);
    if (!existsSync(abs)) continue;
    let parsed: unknown;
    try {
      parsed = JSON.parse(await readFile(abs, "utf8"));
    } catch (err) {
      out.push(
        finding(
          "registry-unparseable",
          "error",
          `Registry is not valid JSON: ${doc} (${String(err)})`,
          doc,
        ),
      );
      continue;
    }
    const result = schema.safeParse(parsed);
    if (!result.success) {
      out.push(
        finding(
          "registry-schema-invalid",
          "error",
          `Registry failed schema validation: ${doc}`,
          doc,
        ),
      );
    }
  }
}

/**
 * Cross-registry referential integrity: every contract a component claims to
 * provide/consume must exist in the contract registry, and every contract's
 * producer/consumer must be a known component. Duplicate ownership of a
 * responsibility (two components claiming the same contract as producer) is an
 * error, per the no-duplicate-ownership rule (ADR-0002).
 */
async function checkRegistryIntegrity(root: string, out: Finding[]): Promise<void> {
  const compAbs = path.join(root, "docs/registries/components.json");
  const conAbs = path.join(root, "docs/registries/contracts.json");
  if (!existsSync(compAbs) || !existsSync(conAbs)) return;

  let components: z.infer<typeof componentSchema>[];
  let contracts: z.infer<typeof contractSchema>[];
  try {
    const c = z
      .object({ components: z.array(componentSchema) })
      .parse(JSON.parse(await readFile(compAbs, "utf8")));
    const t = z
      .object({ contracts: z.array(contractSchema) })
      .parse(JSON.parse(await readFile(conAbs, "utf8")));
    components = c.components;
    contracts = t.contracts;
  } catch {
    return; // schema errors already reported by checkRegistries
  }

  const componentIds = new Set(components.map((c) => c.id));
  const contractIds = new Set(contracts.map((c) => c.id));

  for (const comp of components) {
    for (const id of comp.contractsProvided) {
      if (!contractIds.has(id)) {
        out.push(
          finding(
            "dangling-contract-ref",
            "error",
            `Component ${comp.id} provides unknown contract ${id}`,
            "docs/registries/components.json",
          ),
        );
      }
    }
    for (const id of comp.contractsConsumed) {
      if (!contractIds.has(id)) {
        out.push(
          finding(
            "dangling-contract-ref",
            "error",
            `Component ${comp.id} consumes unknown contract ${id}`,
            "docs/registries/components.json",
          ),
        );
      }
    }
  }

  const producersByContract = new Map<string, string[]>();
  for (const con of contracts) {
    for (const producer of con.producers) {
      if (!componentIds.has(producer)) {
        out.push(
          finding(
            "dangling-component-ref",
            "error",
            `Contract ${con.id} lists unknown producer ${producer}`,
            "docs/registries/contracts.json",
          ),
        );
      }
      const list = producersByContract.get(con.id) ?? [];
      list.push(producer);
      producersByContract.set(con.id, list);
    }
    for (const consumer of con.consumers) {
      if (!componentIds.has(consumer)) {
        out.push(
          finding(
            "dangling-component-ref",
            "error",
            `Contract ${con.id} lists unknown consumer ${consumer}`,
            "docs/registries/contracts.json",
          ),
        );
      }
    }
  }

  for (const [contractId, producers] of producersByContract) {
    if (producers.length > 1) {
      out.push(
        finding(
          "duplicate-contract-producer",
          "error",
          `Contract ${contractId} has multiple producers (${producers.join(", ")}); one writer only`,
          "docs/registries/contracts.json",
        ),
      );
    }
  }

  // Ownership agreement: a component that claims to provide a contract must be listed as a
  // producer of it in the contract registry, and vice versa. This catches a silent double-claim
  // where one component lists another's contract as its own without touching the producers array.
  for (const comp of components) {
    for (const contractId of comp.contractsProvided) {
      const contract = contracts.find((c) => c.id === contractId);
      if (contract !== undefined && !contract.producers.includes(comp.id)) {
        out.push(
          finding(
            "contract-producer-mismatch",
            "error",
            `Component ${comp.id} lists ${contractId} as provided, but ${contractId} does not list ${comp.id} as a producer`,
            "docs/registries/components.json",
          ),
        );
      }
    }
  }
}

async function checkRawSourceIntegrity(root: string, out: Finding[]): Promise<void> {
  for (const [file, expected] of Object.entries(RAW_SOURCE_SHA256)) {
    const abs = path.join(root, file);
    if (!existsSync(abs)) {
      out.push(
        finding("raw-source-missing", "error", `Pinned raw source is missing: ${file}`, file),
      );
      continue;
    }
    const actual = createHash("sha256")
      .update(await readFile(abs))
      .digest("hex");
    if (actual !== expected) {
      out.push(
        finding(
          "raw-source-drift",
          "error",
          `Raw source bytes changed (provenance broken): ${file} expected ${expected} got ${actual}`,
          file,
        ),
      );
    }
  }
}

async function checkAdrs(root: string, out: Finding[]): Promise<void> {
  const adrDir = path.join(root, "docs/architecture/adr");
  const files = await walk(adrDir, (n) => /^ADR-\d{4}-.+\.md$/.test(n));
  for (const abs of files) {
    const file = rel(root, abs);
    const text = await readFile(abs, "utf8");
    for (const section of REQUIRED_ADR_SECTIONS) {
      if (!text.includes(section)) {
        out.push(
          finding(
            "adr-section-missing",
            "error",
            `ADR missing required section "${section}": ${file}`,
            file,
          ),
        );
      }
    }
  }
}

const LINK_PATTERN = /\[[^\]]*\]\(([^)]+)\)/g;

function extractLinks(text: string): string[] {
  const withoutFences = text.replace(/```[\s\S]*?```/g, "");
  const links: string[] = [];
  for (const match of withoutFences.matchAll(LINK_PATTERN)) {
    const target = match[1];
    if (target === undefined) continue;
    links.push(target);
  }
  return links;
}

function isExternal(target: string): boolean {
  return /^(https?:|mailto:|tel:)/.test(target) || target.startsWith("#");
}

async function checkLinks(root: string, out: Finding[]): Promise<void> {
  const mdFiles = await walk(path.join(root, "docs"), (n) => n.endsWith(".md"));
  const rootMd = await walk(
    root,
    (n) => n.endsWith(".md") && !path.join(root, n).includes(`${path.sep}docs${path.sep}`),
  ).catch(() => []);
  const candidates = [...mdFiles, ...rootMd.filter((p) => path.dirname(p) === root)];
  for (const abs of candidates) {
    const file = rel(root, abs);
    const text = await readFile(abs, "utf8");
    for (const target of extractLinks(text)) {
      if (isExternal(target)) continue;
      const clean = target.split("#")[0]?.split("?")[0] ?? "";
      if (clean === "") continue;
      const resolved = path.resolve(path.dirname(abs), clean);
      if (!existsSync(resolved)) {
        out.push(finding("broken-link", "error", `Broken link "${target}" in ${file}`, file));
      }
    }
  }
}

async function checkStageStatuses(root: string, out: Finding[]): Promise<void> {
  const statusDir = path.join(root, "docs/engineering/status");
  const files = await walk(statusDir, (n) => /^S\d{2}\.json$/.test(n));
  for (const abs of files) {
    const file = rel(root, abs);
    let parsed: unknown;
    try {
      parsed = JSON.parse(await readFile(abs, "utf8"));
    } catch (err) {
      out.push(
        finding(
          "stage-status-unparseable",
          "error",
          `Stage status is not valid JSON: ${file} (${String(err)})`,
          file,
        ),
      );
      continue;
    }
    const result = stageStatusSchema.safeParse(parsed);
    if (!result.success) {
      out.push(
        finding(
          "stage-status-schema-invalid",
          "error",
          `Stage status failed schema validation: ${file}`,
          file,
        ),
      );
      continue;
    }
    const { status, evidence } = result.data;
    if (ACCEPTED_STATUSES.has(status)) {
      if (evidence.length === 0) {
        out.push(
          finding(
            "stage-accepted-without-evidence",
            "error",
            `Stage marked ${status} with no evidence link: ${file}`,
            file,
          ),
        );
      }
      for (const ev of evidence) {
        if (!isExternal(ev) && !existsSync(path.resolve(root, ev))) {
          out.push(
            finding(
              "stage-evidence-missing",
              "error",
              `Stage evidence path does not exist: ${ev} (${file})`,
              file,
            ),
          );
        }
      }
    }
  }
}

export async function runGovernance(root: string): Promise<GovernanceResult> {
  const out: Finding[] = [];
  await checkRequiredDocuments(root, out);
  await checkHeaders(root, out);
  await checkRegistries(root, out);
  await checkRegistryIntegrity(root, out);
  await checkRawSourceIntegrity(root, out);
  await checkAdrs(root, out);
  await checkLinks(root, out);
  await checkStageStatuses(root, out);

  const errorCount = out.filter((f) => f.severity === "error").length;
  return {
    findings: out,
    errorCount,
    warnCount: out.length - errorCount,
    ok: errorCount === 0,
  };
}

async function main(): Promise<void> {
  const here = path.dirname(fileURLToPath(import.meta.url));
  const root = process.argv[2] ?? path.resolve(here, "..");
  const result = await runGovernance(root);
  for (const f of result.findings) {
    const where = f.file === undefined ? "" : ` [${f.file}]`;
    process.stdout.write(`${f.severity.toUpperCase()} ${f.code}: ${f.message}${where}\n`);
  }
  process.stdout.write(
    `\nGovernance: ${result.errorCount} error(s), ${result.warnCount} warning(s).\n`,
  );
  if (!result.ok) process.exitCode = 1;
}

if (
  process.argv[1] !== undefined &&
  path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  await main();
}
