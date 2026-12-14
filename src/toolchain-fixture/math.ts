/**
 * Stage 00 toolchain fixture — NOT a product system.
 *
 * Its only job is to prove the toolchain works end to end: strict compile, lint, test.
 * The first real platform stage replaces it. See ADR-0003.
 */
export function add(a: number, b: number): number {
  return a + b;
}
