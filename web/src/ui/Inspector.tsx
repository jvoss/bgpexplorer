import { Addr } from "./NetBox";
import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { call, client, query, type Route, type Summary, type View } from "../lib/api";
import { useState } from "react";
import { useASLabels } from "../lib/asnames";
import { BASIS, follow } from "../lib/bgp";
import { ago, since, stamp } from "../lib/format";
import { timed } from "../lib/live";
import { useAccess } from "../lib/session";
import { fields } from "../lib/versions";
import { showBGP } from "../lib/showbgp";
import { Choice, Copy, Load, Notice, Status } from "./base";
import { Differences } from "./Differences";
import { Anatomy, AS, ASPath } from "./route";
import { Trace } from "./Trace";
import { Versus } from "./Versus";

export interface Destination {
  address?: string | undefined;
  vrf?: string | undefined;
  family?: string | undefined;
  nlri?: string | undefined;
  rd?: string | undefined;
}

const ask = (target: Destination, router: string, at: string | undefined) =>
  call(client.GET("/api/v1/routes/router", { params: { query: { ...query({ ...target, at }), router } } }));

/** Shared by all parts of a page that look at the same router. */
export const routerQuery = (target: Destination, router: string, at: string | undefined) =>
  queryOptions({
    queryKey: ["router", target, router, at],
    queryFn: () => ask(target, router, at),
    placeholderData: keepPreviousData,
    ...timed(at),
  });

/** Everything one router knows about the destination, and why it chose as it did. */
export function Inspector({
  target,
  router,
  at,
  whole = false,
  routers,
  other,
  onOther,
  onSelect,
}: {
  target: Destination;
  router: string;
  at: string | undefined;
  /** With all attributes open, where the router is what the page is about. */
  whole?: boolean;
  /** The routers it can be compared with. */
  routers: Summary[];
  /** Which one it is compared with, where the address of the page says so. */
  other?: string | undefined;
  onOther?: (router: string | undefined) => void;
  /** Draws the way of the traffic, on which another router can be chosen. */
  onSelect?: (router: string) => void;
}) {
  const view = useQuery(routerQuery(target, router, at));
  const [own, setOwn] = useState<string>();
  const [as, setAs] = useState<"details" | "text" | "compare">(other === undefined ? "details" : "compare");
  // Once, like the page around it: what this router has now.
  const now = useQuery({
    queryKey: ["now", "router", target, router],
    queryFn: () => ask(target, router, undefined),
    enabled: at !== undefined,
    staleTime: 60_000,
    retry: false,
  });
  const current = at === undefined || view.data?.router !== router ? undefined : now.data;
  return (
    <aside className={whole ? "inspector whole" : "inspector"} aria-label={`Router ${router}`}>
      <Load of={view}>
        {(v) => (
          <>
            <div className="inspector-head">
              <div>
                <h2>{v.router}</h2>
                <p className="hint">{[v.location, v.addresses[0]].filter(Boolean).join(", ")}</p>
              </div>
              <Choice
                label="Show as"
                value={as}
                options={[
                  ["details", "Details"],
                  ["text", "Text"],
                  ...(routers.length > 1 ? [["compare", "Compare"] as const] : []),
                ]}
                onChange={setAs}
              />
            </div>
            {as === "compare" ? (
              <Versus
                target={target}
                view={v}
                at={at}
                routers={routers}
                other={onOther === undefined ? own : other}
                onOther={onOther ?? setOwn}
              />
            ) : as === "text" ? (
              <>
                <pre className="as-text">{showBGP(v, at)}</pre>
                <Copy text={() => showBGP(v, at)}>Copy text</Copy>
              </>
            ) : (
              <Decision view={v} past={at !== undefined} now={current} whole={whole} onSelect={onSelect} />
            )}
          </>
        )}
      </Load>
    </aside>
  );
}

/** How the route itself spread to this router, which is the way back from where traffic goes. */
function Spread({ via }: { via: string[] }) {
  if (via.length === 0) return null;
  return (
    <p>
      The route came from {via.join(", which had it from ")}
      {via.length > 1 && ", over iBGP reflection"}.
    </p>
  );
}

/** What this router has now that it did not have at the moment of the page. */
function Since({ then, now }: { then: Route | undefined; now: Route | undefined }) {
  if (then === undefined && now === undefined) return null;
  const differ = then === undefined || now === undefined ? [] : fields(then, now);
  return (
    <section aria-label="Since then on this router">
      <h3>Since then on this router</h3>
      {then === undefined ? (
        <p>It had no route, and has one now.</p>
      ) : now === undefined ? (
        <p>It has no route any more.</p>
      ) : differ.length === 0 ? (
        <p>The attributes are the same now.</p>
      ) : (
        <Differences of={differ} before="Then" after="Now" />
      )}
    </section>
  );
}

function Down({ since: at, past }: { since: string | undefined; past: boolean }) {
  return (
    <Notice tone="warning">
      {past ? (
        `The session with this router was down at this time.${at === undefined ? "" : " These are its last known routes."}`
      ) : at === undefined ? (
        "The session with this router is down. This is the last known state."
      ) : (
        <span title={stamp(at)}>Last known, session down since {since(at)}</span>
      )}
    </Notice>
  );
}

interface DecisionProps {
  view: View;
  /** Whether the page shows a moment in the past. */
  past: boolean;
  now: View | undefined;
  whole: boolean;
  onSelect: ((router: string) => void) | undefined;
}

function Decision({ view, past, now, whole, onSelect }: DecisionProps) {
  const { full } = useAccess();
  const route = view.selected[0];
  const as = useASLabels([view.exit.neighbor_as ?? 0]);
  const others = view.selected.slice(1);
  const offers = view.offers ?? 0;
  const received = view.candidates.length > 1 || view.candidates.some((c) => c.route.source === "bmp");
  return (
    <>
      {!view.up && <Down since={route?.last_known_since} past={past} />}
      {now !== undefined && <Since then={route} now={now.selected[0]} />}
      {full && route !== undefined && (
        <Link
          to="/history"
          search={query({ family: route.family, nlri: route.nlri, rd: route.rd, router: view.router })}
        >
          History on this router
        </Link>
      )}
      <p>{follow(view, as)}</p>
      <p className="hint">{BASIS[view.basis].help}.</p>
      {others.length > 0 && (
        <p>
          <Status tone="info">
            It shares traffic over {view.selected.length} paths. The way above and the attributes below are those of the
            first. How much each one carries is not reported.
          </Status>
        </p>
      )}
      {offers > 1 && (
        <p>
          <Status tone="info">
            It offers {offers} paths and does not say which it uses, or whether it shares traffic. The attributes below
            are those of the likely one. BMP with its Loc-RIB would tell.
          </Status>
        </p>
      )}
      {onSelect !== undefined && <Trace view={view} onSelect={onSelect} />}
      {route !== undefined && (
        <>
          <Anatomy route={route} whole={whole} />
          {others.length > 0 && (
            <section aria-label="Also in use">
              <h3>Also in use</h3>
              {others.map((r, i) => (
                <details key={r.id}>
                  <summary>
                    Path {i + 2}, next hop {r.next_hop}
                  </summary>
                  <Anatomy route={r} whole={whole} />
                </details>
              ))}
            </section>
          )}
          <p className="hint">Changed {ago(route.changed_at)}</p>
          <Spread via={view.learned_via} />
        </>
      )}
      {received && (
        <section>
          <h3>{offers > 1 ? "Paths it offers" : "Paths it can choose from"}</h3>
          <ol className="candidates">
            {view.candidates.map((c) => (
              <li key={c.route.id} className={c.selected ? "selected" : undefined}>
                <div>
                  {c.selected ? (
                    <Status tone={offers > 1 ? "info" : "good"}>{offers > 1 ? "Likely in use" : "In use"}</Status>
                  ) : (
                    <span className="quiet">{offers > 1 ? "Offered" : "Not used"}</span>
                  )}
                  <span>
                    <AS n={c.route.peer_as} /> <Addr ip={c.route.peer_address} />
                  </span>
                </div>
                <ASPath route={c.route} />
                <p className="hint">
                  Next hop <span className="addr">{c.route.next_hop}</span>
                </p>
                {c.aspa === "invalid" && (
                  <Status tone="critical">
                    {(c.leakers ?? []).map((n) => `AS${n}`).join(" or ")} was not authorized to pass this on (ASPA)
                  </Status>
                )}
                {!(c.selected && c.verdict.best) && <p className="hint">{c.verdict.reason}</p>}
              </li>
            ))}
          </ol>
          {!view.candidates.some((c) => c.selected) && view.selected.length > 0 && (
            <p className="hint">The path in use was learned from inside the network, not from these neighbors.</p>
          )}
        </section>
      )}
      {!received && view.basis === "advertised" && (
        <p className="hint">Only its chosen path is visible. BMP on this router would show the ones it turned down.</p>
      )}
      {view.advertised_to.length > 0 && <p>Passed on to {view.advertised_to.join(", ")}.</p>}
    </>
  );
}
