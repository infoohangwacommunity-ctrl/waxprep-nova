import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    include: ["src/**/*.test.ts", "scripts/**/*.test.ts", "tests/**/*.test.ts"],
    coverage: {
      provider: "v8",
      include: ["src/**", "scripts/**"],
      exclude: ["**/*.test.ts", "src/toolchain-fixture/**"],
    },
  },
});
