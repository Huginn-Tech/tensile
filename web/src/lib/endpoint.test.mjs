// endpoint.ts (npm test; node --test): a validator's endpoint state as the list, the map, the dial and the filter read
// it. Without the API's `plaintext` field every state is the one it was before app version 12; with it, a lapsed
// certificate beside a plaintext answer is reachable, a certificate that is not this validator's (or no TLS) beside one
// stays a wrong certificate, and a failure with no plaintext answer is what it was. The module is TypeScript with no
// imports, so the test compiles it with the project's own TypeScript.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import ts from "typescript";

const load = (file) => {
  const src = readFileSync(new URL(file, import.meta.url), "utf8");
  const js = ts.transpileModule(src, { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2020 } }).outputText;
  return import(`data:text/javascript;base64,${Buffer.from(js).toString("base64")}`);
};
const { endpointState, isDown, lapsedPlain, otherPlain, plainSilent, lapsedNote } = await load("./endpoint.ts");

const HOST = "203.0.113.7:7980";
/** a validator as /v1/validators lists it, as far as the state reads it */
const val = (identity_status, extra = {}) => ({ host: HOST, reachable: true, endpoint_state: "reachable", identity_status, ...extra });
const down = (extra = {}) => ({ host: HOST, reachable: false, endpoint_state: "unreachable", identity_status: "unreachable", ...extra });

test("without the plaintext field every state is the one it was", () => {
  assert.equal(endpointState(val("verified")), "reachable");
  assert.equal(endpointState(val("unverified")), "reachable");
  assert.equal(endpointState(val("expired", { identity_reason: "cert_expired" })), "cert");
  assert.equal(endpointState(val("mismatch", { identity_reason: "signature_invalid" })), "cert");
  assert.equal(endpointState(val("no_tls")), "cert");
  assert.equal(endpointState(down()), "unreachable");
  assert.equal(endpointState(down({ identity_status: "no_tls" })), "unreachable", "TCP without TLS, two checks in a row");
  // before its first check, or with no host to check
  assert.equal(endpointState({ host: HOST, reachable: null, identity_status: "unknown" }), "none");
  assert.equal(endpointState({ host: "", reachable: null, identity_status: "unknown" }), "none");
  assert.equal(endpointState({ host: HOST, reachable: null, endpoint_state: "none", identity_status: "unknown" }), "none");
  // an answer without endpoint_state is read from reachable
  assert.equal(endpointState({ host: HOST, reachable: true, identity_status: "verified" }), "reachable");
  assert.equal(endpointState({ host: HOST, reachable: true, identity_status: "mismatch" }), "cert");
  assert.equal(endpointState({ host: HOST, reachable: false, identity_status: "unreachable" }), "unreachable");
  for (const v of [val("verified"), val("expired"), val("mismatch"), val("no_tls"), down()]) {
    assert.equal(lapsedPlain(v), false);
    assert.equal(otherPlain(v), false);
    assert.equal(plainSilent(v), false);
  }
  assert.deepEqual(["reachable", "unreachable", "cert", "none"].map(isDown), [false, true, true, false]);
});

test("a lapsed certificate beside a plaintext answer is reachable: not amber, not in the wrong-certificate filter", () => {
  for (const identity_reason of ["cert_expired", "cert_not_yet_valid", "window_empty", "window_too_long"]) {
    const v = val("expired", { identity_reason, plaintext: true });
    assert.equal(endpointState(v), "reachable", identity_reason);
    assert.equal(isDown(endpointState(v)), false, identity_reason);
    assert.equal(lapsedPlain(v), true, identity_reason);
    assert.equal(otherPlain(v), false, identity_reason);
  }
  // the answer without endpoint_state, the same
  assert.equal(endpointState({ host: HOST, reachable: true, identity_status: "expired", plaintext: true }), "reachable");
});

test("a certificate that is not this validator's, or no TLS, beside a plaintext answer stays a wrong certificate", () => {
  for (const v of [val("mismatch", { identity_reason: "signature_invalid", plaintext: true }), val("mismatch", { identity_reason: "no_certificate", plaintext: true }), val("no_tls", { plaintext: true })]) {
    assert.equal(endpointState(v), "cert", v.identity_status);
    assert.equal(isDown(endpointState(v)), true, v.identity_status);
    assert.equal(otherPlain(v), true, v.identity_status);
    assert.equal(lapsedPlain(v), false, v.identity_status);
  }
});

test("a failure with no plaintext answer is what it was", () => {
  for (const v of [val("expired", { identity_reason: "cert_expired", plaintext: false }), val("mismatch", { identity_reason: "signature_invalid", plaintext: false })]) {
    assert.equal(endpointState(v), "cert", v.identity_status);
    assert.equal(plainSilent(v), true, v.identity_status);
    assert.equal(lapsedPlain(v), false, v.identity_status);
    assert.equal(otherPlain(v), false, v.identity_status);
  }
  const off = down({ identity_status: "no_tls", plaintext: false });
  assert.equal(endpointState(off), "unreachable");
  assert.equal(isDown(endpointState(off)), true);
  assert.equal(plainSilent(off), true);
});

test("a verified endpoint is reachable whatever the field says", () => {
  // one check answered in plaintext alone right after one that completed TLS: the earlier certificate verdict stands
  assert.equal(endpointState(val("verified", { plaintext: true })), "reachable");
  assert.equal(lapsedPlain(val("verified", { plaintext: true })), false);
  assert.equal(otherPlain(val("verified", { plaintext: true })), false);
});

test("the note behind the amber dot starts with the certificate's word and says what a client meets", () => {
  const notes = { cert_expired: "Certificate expired. ", cert_not_yet_valid: "Certificate not yet valid. ", window_empty: "Certificate validity window not valid. " };
  for (const [reason, lead] of Object.entries(notes)) {
    const note = lapsedNote(reason);
    assert.ok(note.startsWith(lead), `${reason}: ${note}`);
    assert.ok(note.includes("The default client connects in plaintext and does not check it; a client that requires TLS is refused."), reason);
    assert.ok(!/[—–]/.test(note), `${reason}: no dash`);
    assert.ok(note.endsWith("."), reason);
  }
  assert.equal(lapsedNote("cert_not_yet_valid"), "Certificate not yet valid. The default client connects in plaintext and does not check it; a client that requires TLS is refused. Check the server clock.");
  assert.equal(lapsedNote("cert_expired"), "Certificate expired. The default client connects in plaintext and does not check it; a client that requires TLS is refused. Restart the Fibre server for a new one.");
  assert.equal(lapsedNote("window_too_long"), lapsedNote("window_empty"));
  assert.equal(lapsedNote(undefined), "Certificate validity window not valid. The default client connects in plaintext and does not check it; a client that requires TLS is refused. Restart the Fibre server for a new one.");
});
