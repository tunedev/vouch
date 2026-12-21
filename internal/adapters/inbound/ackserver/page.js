"use strict";

const result = document.getElementById("result");
const rpId = document.body.dataset.rpId;

function decode(s) {
  const bin = atob(s.replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

function encode(buf) {
  const bin = String.fromCharCode(...new Uint8Array(buf));
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

async function post(path, body) {
  const res = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const text = await res.text();
  if (!res.ok) throw new Error(text);
  return text;
}

function assertionJSON(cred) {
  const r = cred.response;
  return {
    id: cred.id, rawId: encode(cred.rawId), type: cred.type,
    response: {
      clientDataJSON: encode(r.clientDataJSON), authenticatorData: encode(r.authenticatorData),
      signature: encode(r.signature), userHandle: r.userHandle ? encode(r.userHandle) : null,
    },
  };
}

function attestationJSON(cred) {
  const r = cred.response;
  return {
    id: cred.id, rawId: encode(cred.rawId), type: cred.type,
    response: { clientDataJSON: encode(r.clientDataJSON), attestationObject: encode(r.attestationObject) },
  };
}

async function ack(id) {
  const base = "/review/" + encodeURIComponent(id);
  const c = JSON.parse(await post(base + "/challenge", {}));
  const cred = await navigator.credentials.get({ publicKey: {
    challenge: decode(c.challenge), rpId, userVerification: "required",
    allowCredentials: (c.credentials || []).map((cid) => ({ type: "public-key", id: decode(cid) })),
  } });
  return post(base + "/ack", { statement: c.statement, assertion: assertionJSON(cred) });
}

async function enroll(algs) {
  const token = location.hash.slice(1);
  const cred = await navigator.credentials.create({ publicKey: {
    challenge: decode(token), rp: { id: rpId, name: "vouch" },
    user: { id: new TextEncoder().encode("vouch"), name: "vouch", displayName: "vouch" },
    pubKeyCredParams: algs,
    authenticatorSelection: { userVerification: "required", residentKey: "preferred" },
    attestation: "none",
  } });
  return post("/enroll", { token, response: attestationJSON(cred) });
}

function wire(button, run) {
  if (!button) return;
  button.addEventListener("click", async () => {
    button.disabled = true;
    result.textContent = "";
    try {
      result.textContent = await run(button);
    } catch (e) {
      result.textContent = e.message;
      button.disabled = false;
    }
  });
}

wire(document.getElementById("ack"), (b) => ack(b.dataset.id));
wire(document.getElementById("enroll"), (b) => enroll(JSON.parse(b.dataset.algs)));
