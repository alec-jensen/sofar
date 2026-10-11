// The browser does the cryptography; these helpers only move bytes in and out of JSON.

const b64u = {
  dec: (s: string) => {
    const p = s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4);
    return Uint8Array.from(atob(p), (c) => c.charCodeAt(0)).buffer;
  },
  enc: (b: ArrayBuffer) => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, ""),
};

export type CreationOptions = { publicKey: { challenge: string; user: { id: string; name: string; displayName: string }; excludeCredentials?: { id: string; type: string }[]; [k: string]: unknown } };

export async function createPasskey(opts: CreationOptions): Promise<unknown> {
  const pk = opts.publicKey;
  const cred = (await navigator.credentials.create({
    publicKey: {
      ...(pk as object),
      challenge: b64u.dec(pk.challenge),
      user: { ...pk.user, id: b64u.dec(pk.user.id) },
      excludeCredentials: (pk.excludeCredentials ?? []).map((c) => ({ ...c, id: b64u.dec(c.id) })),
    } as PublicKeyCredentialCreationOptions,
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("no passkey was made.");
  const r = cred.response as AuthenticatorAttestationResponse;
  return {
    id: cred.id,
    rawId: b64u.enc(cred.rawId),
    type: cred.type,
    response: { clientDataJSON: b64u.enc(r.clientDataJSON), attestationObject: b64u.enc(r.attestationObject) },
    clientExtensionResults: cred.getClientExtensionResults(),
  };
}

export async function getPasskey(opts: { publicKey: { challenge: string; allowCredentials?: { id: string; type: string }[]; [k: string]: unknown } }): Promise<unknown> {
  const pk = opts.publicKey;
  const cred = (await navigator.credentials.get({
    publicKey: { ...(pk as object), challenge: b64u.dec(pk.challenge), allowCredentials: (pk.allowCredentials ?? []).map((c) => ({ ...c, id: b64u.dec(c.id) })) } as PublicKeyCredentialRequestOptions,
  })) as PublicKeyCredential | null;
  if (!cred) throw new Error("no passkey was used.");
  const r = cred.response as AuthenticatorAssertionResponse;
  return {
    id: cred.id,
    rawId: b64u.enc(cred.rawId),
    type: cred.type,
    response: {
      clientDataJSON: b64u.enc(r.clientDataJSON),
      authenticatorData: b64u.enc(r.authenticatorData),
      signature: b64u.enc(r.signature),
      userHandle: r.userHandle ? b64u.enc(r.userHandle) : undefined,
    },
    clientExtensionResults: cred.getClientExtensionResults(),
  };
}
