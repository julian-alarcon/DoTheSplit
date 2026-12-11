// Shared, cached date formatters. Several views render a "MMM / DD" day badge
// next to transactions; constructing Intl.DateTimeFormat per view (or worse,
// per render) re-parses locale data needlessly. `undefined` locale follows the
// runtime, matching moneyFormatter in currencies.ts.

export const monthShortFmt = new Intl.DateTimeFormat(undefined, {
  month: "short",
});

export const dayTwoDigitFmt = new Intl.DateTimeFormat(undefined, {
  day: "2-digit",
});

/** Today in the viewer's time zone, as YYYY-MM-DD (the date inputs' format). */
export function todayISO(): string {
  return Temporal.Now.plainDateISO().toString();
}

/** Calendar date (YYYY-MM-DD) in the viewer's time zone at an RFC3339 instant. */
export function localDateOf(instant: string): string {
  return Temporal.Instant.from(instant).toZonedDateTimeISO(Temporal.Now.timeZoneId()).toPlainDate().toString();
}

/**
 * Calendar date (YYYY-MM-DD) of a date-only value. The SPA sends those as noon
 * UTC (`${date}T12:00:00Z`), so the UTC date is the date the user picked.
 */
export function utcDateOf(instant: string): string {
  return Temporal.Instant.from(instant).toZonedDateTimeISO("UTC").toPlainDate().toString();
}
