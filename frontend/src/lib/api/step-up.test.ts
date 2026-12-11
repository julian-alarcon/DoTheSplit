import { describe, expect, it } from "vitest";
import { stepUpHeader } from "./step-up";

describe("stepUpHeader", () => {
  it("base64-encodes the UTF-8 bytes of the password", () => {
    expect(stepUpHeader("passwordpassword")["X-Step-Up-Password"]).toBe(
      "cGFzc3dvcmRwYXNzd29yZA==",
    );
    const encoded = stepUpHeader("pässwörd-🔑")["X-Step-Up-Password"];
    const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0));
    expect(new TextDecoder().decode(bytes)).toBe("pässwörd-🔑");
  });
});
