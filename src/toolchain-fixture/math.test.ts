import { describe, expect, it } from "vitest";
import { add } from "./math.ts";

describe("toolchain fixture: strict TypeScript compiles and runs under the pinned toolchain", () => {
  it("does real arithmetic", () => {
    expect(add(2, 3)).toBe(5);
  });

  it("type-checks under strict mode (the compiler, not the test, enforces this)", () => {
    const n: number = add(0, 0);
    expect(n).toBe(0);
  });
});
