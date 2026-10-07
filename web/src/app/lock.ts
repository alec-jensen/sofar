// An optional app lock: a PIN asked for when the app comes back from the
// background. The PIN is stored only as a salted hash in this browser; it is a
// convenience against a borrowed phone, not a substitute for the server login.

export type Lock = { enabled: boolean };

const KEY = "sofar.lock";

async function digest(pin: string, salt: string): Promise<string> {
  const data = new TextEncoder().encode(salt + ":" + pin);
  const buf = await crypto.subtle.digest("SHA-256", data);
  return [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

function read(): { salt: string; hash: string } | null {
  try {
    const raw = localStorage.getItem(KEY);
    return raw ? JSON.parse(raw) : null;
  } catch {
    return null;
  }
}

export function getLock(): Lock {
  return { enabled: read() !== null };
}

/** Turn the lock on with a PIN, or off with null. Hashing is async; the lock is on as soon as the call returns. */
export function setLock(pin: string | null): Lock {
  try {
    if (pin === null) localStorage.removeItem(KEY);
    else {
      const salt = crypto.getRandomValues(new Uint8Array(8)).join("");
      localStorage.setItem(KEY, JSON.stringify({ salt, hash: "" }));
      void digest(pin, salt).then((hash) => localStorage.setItem(KEY, JSON.stringify({ salt, hash })));
    }
  } catch {
    /* without storage there is no lock */
  }
  return { enabled: pin !== null };
}

export async function checkPin(pin: string): Promise<boolean> {
  const l = read();
  if (!l || !l.hash) return false;
  return (await digest(pin, l.salt)) === l.hash;
}

/** How long the app may be in the background before it asks again. */
export const LOCK_AFTER_MS = 30_000;
