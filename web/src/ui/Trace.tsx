import { useQuery } from "@tanstack/react-query";
import { Fragment } from "react";
import { type View } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { BASIS } from "../lib/bgp";
import { type Destination, routerQuery } from "./Inspector";
import { AS } from "./route";
import { Load } from "./base";

type Hop = View["trail"][number];

/** AS numbers in the order traffic passes them. Repeats are prepending, not another network. */
function networks(path: number[]): { asn: number; times: number }[] {
  const out: { asn: number; times: number }[] = [];
  for (const asn of path) {
    const last = out.at(-1);
    if (last?.asn === asn) last.times++;
    else out.push({ asn, times: 1 });
  }
  return out;
}

function carries(h: Hop): string {
  if (h.labels.length === 0) return "";
  return `${h.encapsulation === "vxlan" ? "VNI" : "label"} ${h.labels.join(", ")}`;
}

const END: Partial<Record<View["exit"]["kind"], string>> = {
  unresolved: "No peered router owns this next hop. Peer it to see further.",
  loop: "Comes back to a router it already passed.",
  "no-route": "Has no route. Traffic is dropped here.",
};

function Steps({ view, onSelect }: { view: View; onSelect: (router: string) => void }) {
  const { trail, exit } = view;
  const last = trail.at(-1);
  const beyond = exit.kind === "neighbor" ? networks(last?.as_path ?? []) : [];
  const as = useASLabels(beyond.map((n) => n.asn));
  return (
    <ol className="trace" aria-label={`Way from ${view.router}`}>
      {trail.map((h, i) => {
        const next = trail[i + 1];
        return (
          <Fragment key={h.router}>
            <li className={["station", h.basis === "none" ? "assumed" : ""].join(" ")}>
              <button type="button" className="link" onClick={() => onSelect(h.router)}>
                {h.router}
              </button>
              <span className="hint">{h.location ?? "No location"}</span>
              {h.prefix !== "" && <span className="hint addr">{h.prefix}</span>}
              <span className="hint" title={BASIS[h.basis].help}>
                {h.basis === "none" ? "Its own choice is not visible" : BASIS[h.basis].name}
              </span>
              {h.paths > 1 && <span className="hint">Shares traffic over {h.paths} paths</span>}
            </li>
            {next !== undefined && (
              <li className="leg">
                <span className="addr">{h.next_hop}</span>
                <span>{carries(h)}</span>
              </li>
            )}
          </Fragment>
        );
      })}
      {exit.kind === "local" && (
        <>
          <li className="leg" />
          <li className="station end">
            <strong>Destination</strong>
            <span className="hint">Connected to {last?.router}</span>
          </li>
        </>
      )}
      {END[exit.kind] !== undefined && (
        <>
          <li className="leg">
            <span className="addr">{last?.next_hop}</span>
          </li>
          <li className="station trouble">
            <strong>{exit.next_hop ?? exit.router ?? "End"}</strong>
            <span className="hint">{END[exit.kind]}</span>
          </li>
        </>
      )}
      {beyond.map((n, i) => (
        <Fragment key={`${i} ${n.asn}`}>
          <li className={i === 0 ? "leg border" : "leg"}>{i === 0 && <span>Leaves your network</span>}</li>
          <li className="station outside" title={as(n.asn)}>
            <AS n={n.asn} />
            {n.times > 1 && <span className="hint">Prepended {n.times} times</span>}
            {i === beyond.length - 1 && <span className="hint">Origin</span>}
          </li>
        </Fragment>
      ))}
    </ol>
  );
}

/** Follows the traffic of one router: from next hop to next hop inside, then along the AS path. */
export function Trace({
  target,
  router,
  at,
  onSelect,
}: {
  target: Destination;
  router: string;
  at: string | undefined;
  onSelect: (router: string) => void;
}) {
  const view = useQuery(routerQuery(target, router, at));
  return (
    <section>
      <div className="head">
        <h2>Trace from {router}</h2>
        <p>
          Read from what each router reported, not from probes. Core routers that only switch labels are not listed.
        </p>
      </div>
      <Load of={view}>{(v) => (v.trail.length === 0 ? null : <Steps view={v} onSelect={onSelect} />)}</Load>
    </section>
  );
}
