/**
 * A validator's Fibre endpoint as a client finds it at its newest check, from the fields /v1/validators publishes. The
 * list, the map, the providers dial and the validator's page all read it here, so they agree.
 *
 * Until app version 12 a client connects over TLS and checks the certificate, so an endpoint is as good as its
 * certificate. From app version 12 celestia-app's Fibre client connects in plaintext first and never sees the
 * certificate; a check whose TLS handshake or certificate fails then asks once more in plaintext, and the API says
 * what came of it in `plaintext`: true answered, false did not, absent not tried. Everything here is keyed on that
 * field, never on a version: without it every state is the one it was.
 *
 * No imports, so the test (endpoint.test.mjs) compiles this file alone.
 */

/**
 * the endpoint's standing: reachable; unreachable when it did not answer; wrong certificate (cert) when it answered
 * without showing this validator's certificate (no TLS, another key's certificate, or none), or showed one that has
 * lapsed and did not answer in plaintext either; none before its first check. Reachability is the API's
 * endpoint_state when it sends one.
 */
export type EndpointState = "reachable" | "unreachable" | "cert" | "none";
/** the fields of a validator the state is read from (lib/api.ts Validator has them all) */
export type EndpointInput = { host?: string; reachable: boolean | null; endpoint_state?: string; identity_status: string; identity_reason?: string; plaintext?: boolean };
const REJECTED = new Set(["no_tls", "expired", "mismatch"]);

/** the certificate has only lapsed (the right key, its validity window off) and the endpoint answers in plaintext */
export const lapsedPlain = (v: EndpointInput) => v.plaintext === true && v.identity_status === "expired";
/** it answers in plaintext without showing this validator's key: another key's certificate, none, or no TLS */
export const otherPlain = (v: EndpointInput) => v.plaintext === true && (v.identity_status === "mismatch" || v.identity_status === "no_tls");
/** plaintext was tried and did not answer */
export const plainSilent = (v: EndpointInput) => v.plaintext === false;

export function endpointState(v: EndpointInput): EndpointState {
  const s = v.endpoint_state;
  // a registered host this observer has not checked yet is no one's failure
  const reach: "reachable" | "unreachable" | "none" = s === "reachable" || s === "unreachable" || s === "none" ? s
    : !v.host || v.reachable == null ? "none" : v.reachable ? "reachable" : "unreachable";
  // a lapsed certificate beside a plaintext answer stays reachable: the default client connects, and the list says the
  // rest behind an amber dot (lapsedNote)
  return reach === "reachable" && REJECTED.has(v.identity_status) && !lapsedPlain(v) ? "cert" : reach;
}

/** amber on the dial and the map: unreachable, or a wrong certificate, whichever the reason */
export const isDown = (s: EndpointState) => s === "unreachable" || s === "cert";

/**
 * The words behind the amber dot of an endpoint that is reachable in plaintext with a lapsed certificate (lapsedPlain),
 * by the identity reason the check recorded: they start with the certificate's word, then what it means for a client.
 */
export function lapsedNote(reason: string | undefined): string {
  const client = "The default client connects in plaintext and does not check it; a client that requires TLS is refused.";
  switch (reason) {
    case "cert_not_yet_valid": return `Certificate not yet valid. ${client} Check the server clock.`;
    case "cert_expired": return `Certificate expired. ${client} Restart the Fibre server for a new one.`;
    default: return `Certificate validity window not valid. ${client} Restart the Fibre server for a new one.`;
  }
}
