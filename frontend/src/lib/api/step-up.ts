// Step-up DELETEs carry the password in the X-Step-Up-Password header. Header
// values must be Latin-1, so it is the base64 of the UTF-8 password.
export function stepUpHeader(password: string): {
  "X-Step-Up-Password": string;
} {
  const bytes = new TextEncoder().encode(password);
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return { "X-Step-Up-Password": btoa(bin) };
}
