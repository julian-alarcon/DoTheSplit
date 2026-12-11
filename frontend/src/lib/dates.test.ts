import { describe, expect, it } from "vitest";
import { localDateOf, todayISO, utcDateOf } from "./dates";

// Local YYYY-MM-DD via Date's local getters, as an independent reference.
function localYMD(d: Date): string {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}`;
}

describe("todayISO", () => {
  it("returns the viewer's local date, not the UTC one", () => {
    expect(todayISO()).toBe(localYMD(new Date()));
  });
});

describe("localDateOf", () => {
  it("returns the local calendar date of an instant", () => {
    const instant = "2026-12-12T01:30:00Z";
    expect(localDateOf(instant)).toBe(localYMD(new Date(instant)));
  });
});

describe("utcDateOf", () => {
  it("returns the picked date of a noon-UTC date-only value", () => {
    expect(utcDateOf("2026-12-11T12:00:00Z")).toBe("2026-12-11");
  });

  it("normalizes an offset timestamp to UTC first", () => {
    expect(utcDateOf("2026-12-11T07:00:00-05:00")).toBe("2026-12-11");
    expect(utcDateOf("2026-12-11T20:00:00-05:00")).toBe("2026-12-12");
  });
});
