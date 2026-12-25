import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { call, client, query, type View } from "../lib/api";
import { BASIS, follow } from "../lib/bgp";
import { ago } from "../lib/format";
import { timed } from "../lib/live";
import { Load, Notice, Status } from "./base";
import { Anatomy, ASPath } from "./route";

export interface Destination {
  address?: string | undefined;
  vrf?: string | undefined;
  family?: string | undefined;
  nlri?: string | undefined;
  rd?: string | undefined;
}

/** Everything one router knows about the destination, and why it chose as it did. */
export function Inspector({ target, router, at }: { target: Destination; router: string; at: string | undefined }) {
  const view = useQuery({
    queryKey: ["router", target, router, at],
    queryFn: () =>
      call(client.GET("/api/v1/routes/router", { params: { query: { ...query({ ...target, at }), router } } })),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  return (
    <aside className="inspector" aria-label={`Router ${router}`}>
      <Load of={view}>{(v) => <Decision view={v} />}</Load>
    </aside>
  );
}

function Decision({ view }: { view: View }) {
  const route = view.selected[0];
  const received = view.candidates.length > 1 || view.candidates.some((c) => c.route.source === "bmp");
  return (
    <>
      <div>
        <h2>{view.router}</h2>
        <p className="hint">{[view.location, view.addresses[0]].filter(Boolean).join(", ")}</p>
      </div>
      {!view.up && <Notice tone="warning">The session with this router is down. This is the last known state.</Notice>}
      <p>{follow(view)}</p>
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
                    AS{c.route.peer_as} <span className="addr quiet">{c.route.peer_address}</span>
                  </span>
                </div>
                <ASPath route={c.route} />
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
          <Anatomy route={route} />
        </>
      )}
    </>
  );
}
