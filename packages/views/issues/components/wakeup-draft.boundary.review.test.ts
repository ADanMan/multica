// @vitest-environment node
import { describe, expect, it } from "vitest";
import { buildWakeupInput, emptyWakeupDraft } from "./wakeup-draft";

const dates = [
  "2027-01-01", "2027-03-14", "2027-03-28", "2027-04-03", "2027-04-04",
  "2027-09-04", "2027-09-05", "2027-10-03", "2027-10-31", "2027-11-07", "2027-12-31",
];
const now = new Date("2026-12-21T00:00:00Z");

describe("recurring wakeup expiration boundary", () => {
  it.each(["UTC", ...Intl.supportedValuesOf("timeZone")])("ends the selected day in %s", (timezone) => {
    const format = new Intl.DateTimeFormat("en-CA", {
      timeZone: timezone, year: "numeric", month: "2-digit", day: "2-digit",
    });
    const calendarDate = (instant: number) => {
      const parts = format.formatToParts(instant);
      return ["year", "month", "day"].map((type) => parts.find((part) => part.type === type)?.value).join("-");
    };
    for (const until of dates) {
      const result = buildWakeupInput({
        ...emptyWakeupDraft("synthetic-agent", timezone, now),
        condition: "recurring", recurrence: "daily", until, instruction: "Check status",
      }, now);
      expect(result).toHaveProperty("input.expires_at");
      if (!("input" in result) || !result.input.expires_at) throw new Error(`Missing expiration for ${timezone}/${until}`);
      const expiration = Date.parse(result.input.expires_at);
      expect(calendarDate(expiration), `${timezone}/${until}: expiration`).toBe(until);
      expect(calendarDate(expiration + 1000) > until, `${timezone}/${until}: next second enters a later date`).toBe(true);
    }
  });
});
