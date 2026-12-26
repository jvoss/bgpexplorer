import { Addr } from "./NetBox";
import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { call, client, query, type Route, type View } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { BASIS, follow } from "../lib/bgp";
import { ago } from "../lib/format";
import { timed } from "../lib/live";
import { useAccess } from "../lib/session";
import { fields } from "../lib/versions";
import { Load, Notice, Status } from "./base";
import { Differences } from "./Differences";
import { Anatomy, AS, ASPath } from "./route";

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
export function Inspector({ target, router, at }: { target: Destination; router: string; at: string | undefined }) {
  const view = useQuery(routerQuery(target, router, at));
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
    <aside className="inspector" aria-label={`Router ${router}`}>
      <Load of={view}>{(v) => <Decision view={v} now={current} />}</Load>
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

function Decision({ view, now }: { view: View; now: View | undefined }) {
  const { full } = useAccess();
  const route = view.selected[0];
  const as = useASLabels([view.exit.neighbor_as ?? 0]);
  const received = view.candidates.length > 1 || view.candidates.some((c) => c.route.source === "bmp");
  return (
    <>
      <div>
        <h2>{view.router}</h2>
        <p className="hint">{[view.location, view.addresses[0]].filter(Boolean).join(", ")}</p>
      </div>
      {!view.up && <Notice tone="warning">The session with this router is down. This is the last known state.</Notice>}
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
      {received && (
        <section>
          <h3>Paths it can choose from</h3>
          <ol className="candidates">
            {view.candidates.map((c) => (
              <li key={c.route.id} className={c.selected ? "selected" : undefined}>
                <div>
                  {c.selected ? <Status tone="good">In use</Status> : <span className="quiet">Not used</span>}
                  <span>
                    <AS n={c.route.peer_as} /> <Addr ip={c.route.peer_address} />
                  </span>
                </div>
                <ASPath route={c.route} />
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
      {route !== undefined && (
        <>
          <p className="hint">Changed {ago(route.changed_at)}</p>
          <Spread via={view.learned_via} />
          <Anatomy route={route} />
        </>
      )}
    </>
  );
}
