import { afterEach, expect, test, vi } from "vitest";
import { getExposedRuntimeEnv } from "./runtimeEnv.ts";

afterEach(() => vi.unstubAllEnvs());

test("uses the cell that the app is installed in", () => {
  vi.stubEnv("CELL_ID", "cell");
  vi.stubEnv("CELL_NAME", "my-cell");
  expect(getExposedRuntimeEnv().CELL_ID).toBe("my-cell");
});

test("uses the cell of .env.local with pnpm dev", () => {
  vi.stubEnv("NODE_ENV", "development");
  vi.stubEnv("CELL_ID", "cell");
  vi.stubEnv("CELL_NAME", "my-cell");
  expect(getExposedRuntimeEnv().CELL_ID).toBe("cell");
});
