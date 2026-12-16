// @vitest-environment node
import { describe, expect, it } from "vitest";
import { parseStructured } from "./parse-structured";

describe("unsafe YAML integer keys and string keys", () => {
  it.each(["9007199254740993", "-9007199254740993"])(
    "rejects a quoted key that would overwrite integer %s",
    (key) => {
      const result = parseStructured(`${key}: integer record\n"${key}": string record\n`, "yaml");
      expect(result.ok).toBe(false);
    },
  );

  it.each(["9007199254740993", "-9007199254740993"])(
    "rejects integer %s that would overwrite a quoted key",
    (key) => {
      const result = parseStructured(`"${key}": string record\n${key}: integer record\n`, "yaml");
      expect(result.ok).toBe(false);
    },
  );

  it.each([
    ["9007199254740993", "9007199254740994"],
    ["-9007199254740993", "-9007199254740994"],
  ])("keeps distinct integer %s and quoted %s keys", (integer, quoted) => {
    expect(parseStructured(`${integer}: integer record\n"${quoted}": string record\n`, "yaml"))
      .toEqual({ ok: true, value: { [integer]: "integer record", [quoted]: "string record" } });
  });

  it("retains duplicate detection for two identical quoted keys", () => {
    expect(parseStructured('"9007199254740993": first\n"9007199254740993": second\n', "yaml").ok)
      .toBe(false);
  });

  it("retains duplicate detection for an integer and an equivalent float", () => {
    expect(parseStructured("9007199254740992: first\n9007199254740992.0: second\n", "yaml").ok)
      .toBe(false);
  });
});
