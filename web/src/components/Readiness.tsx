import type { Validator } from "@/lib/api";

/**
 * How much of the bonded stake has a Fibre provider registered. A
 * MsgPayForFibre settles only with signatures from validators holding at
 * least floor(2/3 of total voting power) (x/fibre, keeper/msg_server.go), and
 * a validator signs only through a Fibre server it has registered in
 * x/valaddr. Both halves are the chain's own records: the bonded set from
 * x/staking, the providers from x/valaddr AllBondedFibreProviders. Whether a
 * host answers is this observer's check, and stays in the table.
 */

/**
 * the endpoint's standing at its newest check: reachable; unreachable when it did not answer; wrong certificate (cert)
 * when it answered without showing this validator's certificate (no TLS, another key's, or none) or showed one that has
 * lapsed, unless, from app version 12, a lapsed one answers in plaintext, as the default client connects: it is then
 * reachable; none before its first check. The rule is lib/endpoint.ts, which the list and the validator's page read
 * too; the dial and the map take it from here.
 */
export { type EndpointState, endpointState, isDown } from "@/lib/endpoint";

export function bondedOf(rows: Validator[]): Validator[] {
  return rows.filter((v) => !v.jailed && (!v.bond_status || v.bond_status === "BOND_STATUS_BONDED"));
}

export function readiness(rows: Validator[]) {
  const bonded = bondedOf(rows);
  const total = bonded.reduce((s, v) => s + (v.voting_power || 0), 0);
  const registered = bonded.filter((v) => !!v.host);
  const regPower = registered.reduce((s, v) => s + (v.voting_power || 0), 0);
  const quorum = Math.floor((total * 2) / 3);
  // one decimal, like the rest of the dial; only all of it reads "100%" and only none of it "0%". A share that one
  // decimal would round to either end gets a second one, and past that a bound, as pct2 in lib/api.ts does
  const pct = (n: number) => {
    if (total <= 0) return "—";
    if (n >= total) return "100%";
    if (n <= 0) return "0%";
    const v = (100 * n) / total;
    for (const d of [1, 2]) {
      const s = v.toFixed(d);
      if (Number(s) > 0 && Number(s) < 100) return `${s}%`;
    }
    return v > 50 ? ">99.99%" : "<0.01%";
  };
  return { bonded, total, registered, regPower, quorum, pct };
}
