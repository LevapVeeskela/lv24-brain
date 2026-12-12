/** The server's password rule (internal/auth/password.go): 10 to 1,024 bytes of UTF-8. */
export const MIN_PASSWORD_BYTES = 10;
export const MAX_PASSWORD_BYTES = 1024;
/** Length of a generated password: about 116 bits from a 57-letter alphabet without look-alikes. */
export const GENERATED_PASSWORD_LENGTH = 20;

const ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";

export function passwordProblem(password: string): "tooShort" | "tooLong" | null {
  const bytes = new TextEncoder().encode(password).length;
  if (bytes < MIN_PASSWORD_BYTES) return "tooShort";
  return bytes > MAX_PASSWORD_BYTES ? "tooLong" : null;
}

/** A random password from the browser's CSPRNG, without bias (rejection sampling). */
export function generatePassword(random: (bytes: Uint8Array) => void = (bytes) => crypto.getRandomValues(bytes)): string {
  const limit = 256 - (256 % ALPHABET.length);
  let out = "";
  const buffer = new Uint8Array(GENERATED_PASSWORD_LENGTH * 2);
  while (out.length < GENERATED_PASSWORD_LENGTH) {
    random(buffer);
    for (const byte of buffer) {
      if (byte < limit && out.length < GENERATED_PASSWORD_LENGTH) out += ALPHABET[byte % ALPHABET.length];
    }
  }
  return out;
}

/** The server requires a login and trims it; it checks nothing else. */
export const loginProblem = (login: string): "empty" | null => (login.trim() ? null : "empty");
