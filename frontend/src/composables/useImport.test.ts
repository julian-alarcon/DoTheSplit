import { describe, expect, it } from "vitest";
import { firstCsvCurrency, groupNameFromFilename, memberNamesFromCsv, readCsvText } from "./useImport";

describe("groupNameFromFilename", () => {
  it("strips the DoTheSplit export suffix and date", () => {
    expect(groupNameFromFilename("prost_2026-06-10_export.csv")).toBe("prost");
  });

  it("turns separators into spaces", () => {
    expect(groupNameFromFilename("trip_to_tokyo_2024-01-02_export.csv")).toBe("trip to tokyo");
  });

  it("handles an arbitrary Splitwise file name", () => {
    expect(groupNameFromFilename("my-splitwise-export.csv")).toBe("my splitwise export");
  });

  it("keeps a plain stem when there is no suffix", () => {
    expect(groupNameFromFilename("Groceries.csv")).toBe("Groceries");
  });
});

describe("memberNamesFromCsv", () => {
  it("returns the user columns of a plain Splitwise header", () => {
    const csv = "Date,Description,Category,Cost,Currency,Alice,Bob\n";
    expect(memberNamesFromCsv(csv)).toEqual(["Alice", "Bob"]);
  });

  it("skips the DoTheSplit optional metadata columns", () => {
    // The server strips Time/Payer/Notes/Created/CreatedBy before counting
    // members; the client must agree or the member count mismatches and the
    // import fails. This is the regression the import fix addresses.
    const csv =
      "Date,Description,Category,Cost,Currency,Time,Payer,Notes,Created,CreatedBy,Alice,Bob\n";
    expect(memberNamesFromCsv(csv)).toEqual(["Alice", "Bob"]);
  });

  it("matches the optional columns case-insensitively", () => {
    const csv = "Date,Description,Category,Cost,Currency,time,NOTES,Alice,Bob\n";
    expect(memberNamesFromCsv(csv)).toEqual(["Alice", "Bob"]);
  });

  it("treats a member literally named like a metadata column after the run ends", () => {
    // Only a *contiguous* leading run of optional columns is skipped; a member
    // column that happens to share a name is preserved once real members begin.
    const csv = "Date,Description,Category,Cost,Currency,Time,Alice,Notes\n";
    expect(memberNamesFromCsv(csv)).toEqual(["Alice", "Notes"]);
  });

  it("returns [] when the fixed prefix does not match", () => {
    expect(memberNamesFromCsv("Foo,Bar,Baz,Qux,Quux,Alice,Bob\n")).toEqual([]);
  });

  it("returns [] when there are fewer than two member columns", () => {
    expect(memberNamesFromCsv("Date,Description,Category,Cost,Currency,Alice\n")).toEqual([]);
  });
});

describe("firstCsvCurrency", () => {
  it("returns the first valid ISO code from the Currency column", () => {
    const csv = "Date,Description,Category,Cost,Currency,Alice,Bob\n2024-01-01,Lunch,Food,10,USD,10,-10\n";
    expect(firstCsvCurrency(csv)).toBe("USD");
  });

  it("defaults to EUR when no valid code is present", () => {
    expect(firstCsvCurrency("Date,Description,Category,Cost,Currency,Alice,Bob\n")).toBe("EUR");
  });
});

describe("readCsvText", () => {
  it("reads UTF-8, including non-ASCII", async () => {
    const bytes = new TextEncoder().encode("Date,Description\n2026-01-01,Café ü\n");
    expect(await readCsvText(new Blob([bytes]))).toBe("Date,Description\n2026-01-01,Café ü\n");
  });

  it("drops a UTF-8 BOM like File.text() does", async () => {
    const bytes = new Uint8Array([0xef, 0xbb, 0xbf, ...new TextEncoder().encode("Date")]);
    expect(await readCsvText(new Blob([bytes]))).toBe("Date");
  });

  it("rejects Latin-1 instead of turning é into U+FFFD", async () => {
    const latin1 = new Uint8Array([...new TextEncoder().encode("Caf"), 0xe9]);
    expect(await readCsvText(new Blob([latin1]))).toBeNull();
  });
});
