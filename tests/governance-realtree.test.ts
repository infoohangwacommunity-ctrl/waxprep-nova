import { spawnSync } from "node:child_process";
/**
 * Drill D9, "real tree" half: proves the governance command actually discriminates
 * on the repository itself, not only on temp fixtures. We mutate one required doc
 * and one ADR in place, run the real `node scripts/governance.ts`, then restore.
 *
 * Uses a copy-free approach: read the originals, break them, run, restore.
 */
import { readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

function runGovernance(): { status: number | null; stdout: string } {
  const proc = spawnSync(process.execPath, [path.join(root, "scripts/governance.ts")], {
    cwd: root,
    encoding: "utf8",
    timeout: 20_000,
  });
  return { status: proc.status, stdout: `${proc.stdout}${proc.stderr}` };
}

describe("governance on the real tree (drill D9)", () => {
  it("passes on the repository as committed", () => {
    const { status, stdout } = runGovernance();
    expect(stdout).toContain("Governance: 0 error(s)");
    expect(status).toBe(0);
  });

  it("fails when a real required document is removed, then restores it", async () => {
    const target = path.join(root, "docs/product/glossary.md");
    const original = await readFile(target, "utf8");
    try {
      await writeFile(target, "# emptied\n", "utf8");
      const { status, stdout } = runGovernance();
      expect(status).not.toBe(0);
      expect(stdout).toContain("doc-header-missing");
    } finally {
      await writeFile(target, original, "utf8");
    }
  });

  it("fails when a real ADR loses a required section, then restores it", async () => {
    const target = path.join(root, "docs/architecture/adr/ADR-0001-use-adrs.md");
    const original = await readFile(target, "utf8");
    try {
      await writeFile(target, original.replace("## Alternatives considered", "## Notes"), "utf8");
      const { status, stdout } = runGovernance();
      expect(status).not.toBe(0);
      expect(stdout).toContain("adr-section-missing");
    } finally {
      await writeFile(target, original, "utf8");
    }
  });
});
