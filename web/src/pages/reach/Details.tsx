import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { call, client, type Fleet, query } from "../../lib/api";
import { exitName, neighbors, RPKI } from "../../lib/bgp";
import { useASLabels } from "../../lib/asnames";
import { plural } from "../../lib/format";
import type { Group } from "../../lib/groups";
import { timed } from "../../lib/live";
import { kindsQuery } from "../../lib/queries";
import { useAccess } from "../../lib/session";
import { Load, Status } from "../../ui/base";
import { type Destination, routerQuery } from "../../ui/Inspector";
import { Sides } from "../../ui/Sides";
import { Anatomy, AS } from "../../ui/route";

interface DetailsProps {
  target: Destination;
  of: Fleet;
  group: Group;
  at: string | undefined;
  onRouter: (router: string) => void;
}

const link = (name: string, onRouter: (router: string) => void) => (
  <button type="button" className="link" onClick={() => onRouter(name)}>
    {name}
  </button>
);

/**
 * How the routers of one location see the destination: side by side, one for
 * each route in use there, with the reason why they differ.
 */
export function LocationDetails({ target, of, group, at, onRouter }: DetailsProps) {
  const as = useASLabels(neighbors(of.exits));
  const differ = group.ways.length > 1;
  const [first, second, third] = (
    differ
      ? group.ways.map((w) => w.routers[0])
      : group.routers.toSorted((a, b) => Number(b.basis === "loc-rib") - Number(a.basis === "loc-rib"))
  ).map((r) => r?.router ?? "");
  const pair = { router: first ?? "", with: second ?? "" };
  const both = useQuery({
    queryKey: ["compare", target, pair.router, pair.with, at],
    queryFn: () =>
      call(client.GET("/api/v1/routes/compare", { params: { query: { ...query({ ...target, at }), ...pair } } })),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  const more = useQuery({ ...routerQuery(target, third ?? "", at), enabled: third !== undefined });
  const exit = of.exits[group.ways[0]?.exit ?? -1];
  return (
    <aside className="inspector whole" aria-label={`Location ${group.name}`}>
      <div>
        <h2>{group.name}</h2>
        <p className="hint">
          {plural(group.routers.length, "router")},{" "}
          {differ
            ? `${group.ways.length} different ways`
            : `all through ${exit === undefined ? "the same exit" : exitName(exit, as)}`}
        </p>
      </div>
      <Load of={both}>
        {(c) => {
          const views = [...c.routers, ...(third !== undefined && more.data !== undefined ? [more.data] : [])];
          return (
            <>
              {differ && (
                <div className="why">
                  <p>{c.headline}</p>
                  {c.reasons.map((r) => (
                    <p key={r}>{r}</p>
                  ))}
                </div>
              )}
              <Sides of={views} heads={views.map((v) => link(v.router, onRouter))} />
              {(differ ? group.ways.length : group.routers.length) > views.length && (
                <p className="hint">
                  {differ
                    ? `The ${views.length} most used of ${group.ways.length} ways, each on one router.`
                    : `${views.length} of ${group.routers.length} routers.`}
                </p>
              )}
            </>
          );
        }}
      </Load>
      {group.routers.length > 2 && <Members of={group} onRouter={onRouter} />}
    </aside>
  );
}

/** One path with every attribute, and who uses it. */
export function PathDetails({ of, group, at, onRouter }: DetailsProps) {
  const as = useASLabels(neighbors(of.exits));
  const use = of.paths[group.ways[0]?.path ?? -1];
  const exits = [...new Set(group.ways.map((w) => w.exit))].flatMap((e) => of.exits[e] ?? []);
  return (
    <aside className="inspector whole" aria-label="Chosen path">
      <div>
        <h2>
          {group.key === "none"
            ? "No route"
            : exits.length === 0
              ? "Used besides another path"
              : `Through ${exits
                  .slice(0, 2)
                  .map((e) => exitName(e, as))
                  .join(" and ")}`}
        </h2>
        <p className="hint">
          {group.routers.length} of {plural(of.routers.length, "router")}
        </p>
      </div>
      {use !== undefined && group.key !== "none" && (
        <>
          <Origins route={use.route} at={at} />
          <p className="hint">As {use.route.router_name} has it. The next hop can differ on others.</p>
          <Anatomy route={use.route} whole />
        </>
      )}
      <Members of={group} onRouter={onRouter} />
    </aside>
  );
}

const FEW = 12;
const STEP = 100;

function Members({ of, onRouter }: { of: Group; onRouter: (router: string) => void }) {
  const [shown, setShown] = useState(FEW);
  const rest = of.routers.length - shown;
  return (
    <section aria-label="Routers here">
      <h3>{of.key === "none" ? "Routers without it" : "Look at one router"}</h3>
      <p className="way-routers">
        {of.routers.slice(0, shown).map((r) => (
          <span key={r.router}>{link(r.router, onRouter)}</span>
        ))}
        {rest > 0 && (
          <button type="button" className="link more-names" onClick={() => setShown(shown + STEP)}>
            Show {Math.min(rest, STEP)} more
          </button>
        )}
      </p>
    </section>
  );
}

/** Who may announce the prefix. */
function Origins({ route, at }: { route: Fleet["paths"][number]["route"]; at: string | undefined }) {
  const { full } = useAccess();
  const kinds = useQuery({ ...kindsQuery, enabled: full });
  const rpki = kinds.data?.items.find((k) => k.kind === "rpki-invalid")?.enabled !== false;
  const key = { rd: route.rd, at };
  const detail = useQuery({
    enabled: full,
    queryKey: ["detail", { family: route.family, nlri: route.nlri, ...key }],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/detail", {
          params: { query: { ...query(key), family: route.family, nlri: route.nlri } },
        }),
      ),
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  return (detail.data?.origins ?? [])
    .filter((o) => o.asn === route.origin_as)
    .map((o) => {
      const state = RPKI[o.state] ?? { name: o.state, tone: "neutral" as const };
      return (
        <p key={o.asn}>
          Originated by <AS n={o.asn} q={`origin:${o.asn}`} />{" "}
          {rpki && o.state !== "unknown" && <Status tone={state.tone}>{state.name}</Status>}
          {(rpki ? o.roas : []).slice(0, 5).map((r) => (
            <span key={`${r.prefix}-${r.asn}-${r.max_length}`} className="hint">
              {" "}
              AS{r.asn} may announce {r.prefix} up to /{r.max_length}
            </span>
          ))}
        </p>
      );
    });
}
