import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  REQUIRED_ADR_SECTIONS,
  REQUIRED_DOCUMENTS,
  REQUIRED_HEADER_FIELDS,
  runGovernance,
} from "./governance.ts";

/**
 * Drill D9 — structural conformance.
 * Proves the governance check passes on a clean tree and fails on each planted defect.
 */

const HEADER = REQUIRED_HEADER_FIELDS.map((f) => `${f} test`).join(" · ");

async function write(root: string, rel: string, content: string): Promise<void> {
  const abs = path.join(root, rel);
  await mkdir(path.dirname(abs), { recursive: true });
  await writeFile(abs, content, "utf8");
}

async function buildCleanTree(root: string): Promise<void> {
  for (const doc of REQUIRED_DOCUMENTS) {
    if (doc.endsWith(".json")) continue;
    // Minimal valid content: header block + nothing else. Link-free so no broken links.
    await write(root, doc, `${HEADER}\n\n# ${path.basename(doc)}\n`);
  }
  await write(root, "docs/registries/components.json", JSON.stringify({ components: [] }));
  await write(root, "docs/registries/contracts.json", JSON.stringify({ contracts: [] }));
  await write(root, "docs/registries/dependencies.json", JSON.stringify({ dependencies: [] }));
  await write(
    root,
    "docs/engineering/status/S00.json",
    JSON.stringify({
      stage: "S00",
      status: "in-verification",
      evidence: [],
      updated: "2026-12-14",
    }),
  );
  await write(
    root,
    "docs/architecture/adr/ADR-0001-test.md",
    `${HEADER}\n\n# ADR-0001\n\n${REQUIRED_ADR_SECTIONS.map((s) => `${s}\n\ntext\n`).join("\n")}`,
  );
}

describe("governance check (drill D9)", () => {
  let root: string;

  beforeEach(async () => {
    root = await mkdtemp(path.join(tmpdir(), "gov-"));
    await buildCleanTree(root);
  });

  afterEach(async () => {
    await rm(root, { recursive: true, force: true });
  });

  it("passes on a clean tree", async () => {
    const result = await runGovernance(root);
    expect(result.findings).toEqual([]);
    expect(result.ok).toBe(true);
  });

  it("fails when a required document is missing", async () => {
    await rm(path.join(root, "docs/product/glossary.md"));
    const result = await runGovernance(root);
    expect(result.ok).toBe(false);
    expect(
      result.findings.some(
        (f) => f.code === "required-document-missing" && f.file === "docs/product/glossary.md",
      ),
    ).toBe(true);
  });

  it("fails when a registry does not parse", async () => {
    await write(root, "docs/registries/contracts.json", "{ not json ");
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "registry-unparseable")).toBe(true);
  });

  it("fails when a registry fails schema validation", async () => {
    await write(
      root,
      "docs/registries/components.json",
      JSON.stringify({ components: [{ id: "x" }] }),
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "registry-schema-invalid")).toBe(true);
  });

  it("fails when an ADR lacks a required section", async () => {
    await write(
      root,
      "docs/architecture/adr/ADR-0002-broken.md",
      `${HEADER}\n\n## Context\n\nonly context\n`,
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "adr-section-missing")).toBe(true);
  });

  it("fails when a local documentation link is broken", async () => {
    await write(
      root,
      "docs/engineering/README.md",
      `${HEADER}\n\nSee [missing](./does-not-exist.md).\n`,
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "broken-link")).toBe(true);
  });

  it("fails when a stage is marked accepted without an evidence link", async () => {
    await write(
      root,
      "docs/engineering/status/S00.json",
      JSON.stringify({ stage: "S00", status: "accepted", evidence: [], updated: "2026-12-14" }),
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "stage-accepted-without-evidence")).toBe(true);
  });

  it("fails when a document header is missing fields", async () => {
    await write(root, "docs/product/product-definition.md", "# no header\n\nbody\n");
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "doc-header-missing")).toBe(true);
  });

  it("fails when a component references an unknown contract", async () => {
    await write(
      root,
      "docs/registries/components.json",
      JSON.stringify({
        components: [
          {
            id: "C-x",
            name: "X",
            owningStage: "UNASSIGNED",
            responsibility: "r",
            dataOwned: [],
            contractsProvided: ["CT-does-not-exist"],
            contractsConsumed: [],
            mustNotDo: [],
            status: "not-started",
          },
        ],
      }),
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "dangling-contract-ref")).toBe(true);
  });

  it("fails when a contract lists an unknown producer", async () => {
    await write(
      root,
      "docs/registries/contracts.json",
      JSON.stringify({
        contracts: [
          {
            id: "CT-y",
            name: "Y",
            ownerStage: "UNASSIGNED",
            version: "0.0.0-reserved",
            purpose: "p",
            producers: ["C-ghost"],
            consumers: [],
            schemaLocation: null,
            compatibilityPolicy: "breaking needs new version",
            status: "not-started",
          },
        ],
      }),
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "dangling-component-ref")).toBe(true);
  });

  it("fails when two components claim to produce the same contract (one writer rule)", async () => {
    await write(
      root,
      "docs/registries/components.json",
      JSON.stringify({
        components: [
          {
            id: "C-a",
            name: "A",
            owningStage: "UNASSIGNED",
            responsibility: "r",
            dataOwned: [],
            contractsProvided: ["CT-z"],
            contractsConsumed: [],
            mustNotDo: [],
            status: "not-started",
          },
          {
            id: "C-b",
            name: "B",
            owningStage: "UNASSIGNED",
            responsibility: "r",
            dataOwned: [],
            contractsProvided: ["CT-z"],
            contractsConsumed: [],
            mustNotDo: [],
            status: "not-started",
          },
        ],
      }),
    );
    await write(
      root,
      "docs/registries/contracts.json",
      JSON.stringify({
        contracts: [
          {
            id: "CT-z",
            name: "Z",
            ownerStage: "UNASSIGNED",
            version: "0.0.0-reserved",
            purpose: "p",
            producers: ["C-a", "C-b"],
            consumers: [],
            schemaLocation: null,
            compatibilityPolicy: "breaking needs new version",
            status: "not-started",
          },
        ],
      }),
    );
    const result = await runGovernance(root);
    expect(result.findings.some((f) => f.code === "duplicate-contract-producer")).toBe(true);
  });
});
