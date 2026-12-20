// @vitest-environment node
import { describe, expect, it } from "vitest";
import { getDefaultCommandForFamily, RUNTIME_TYPES } from "./runtime-profile-catalog";

describe("custom runtime command coverage", () => {
  it.each(RUNTIME_TYPES)("provides a nonempty command for selectable runtime %s", (runtime) => {
    expect(getDefaultCommandForFamily(runtime)).toEqual(expect.stringMatching(/\S/));
  });

  it("uses the Oh My Pi executable rather than the shared Pi protocol name", () => {
    expect(getDefaultCommandForFamily("omp")).toBe("omp");
    expect(getDefaultCommandForFamily("pi")).toBe("pi");
  });
});
