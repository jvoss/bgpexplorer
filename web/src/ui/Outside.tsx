import { PathCell } from "./PathCell";
import { useQuery } from "@tanstack/react-query";
import type { CSSProperties } from "react";
import { Link } from "@tanstack/react-router";
import { call, client, type SourceAnswer } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { count, plural } from "../lib/format";
import {
  combine,
  type Entrance,
  entrances,
  joins,
  type Ours,
  percent,
  seenBy,
  span,
  strangers,
  verdict,
  type World,
} from "../lib/outside";
import { sourcesQuery } from "../lib/queries";
import { useCan } from "../lib/session";
import { Load, Status, Table } from "./base";
import { AS } from "./route";

function Facts({ list }: { list: { name: string; value: string }[] }) {
  return (
    <dl className="facts">
      {list.map((f) => (
        <div className="fact" key={f.name}>
          <dt>{f.name}</dt>
          <dd>{f.value}</dd>
        </div>
      ))}
    </dl>
  );
}

const PROBLEM: Record<SourceAnswer["state"], string> = {
  answered: "",
  unknown: "Knows nothing about it.",
  refused: "Not asked.",
  failed: "Did not answer.",
};

/** What one source says beside routes. */
function One({ of: a }: { of: SourceAnswer }) {
  const facts = [...(a.prefix?.facts ?? [])];
  if (a.prefix?.first_seen !== undefined) facts.push({ name: "First seen", value: a.prefix.first_seen.slice(0, 10) });
  return (
    <section>
      <h3>{a.title}</h3>
      {a.state !== "answered" && (
        <p className="quiet">
          {PROBLEM[a.state]} {a.problem}
        </p>
      )}
      {facts.length > 0 && <Facts list={facts} />}
    </section>
  );
}

const useOutside = (resource: string) => {
  const sources = useQuery(sourcesQuery);
  const on = (sources.data?.policy.enabled.length ?? 0) > 0;
  const found = useQuery({
    queryKey: ["outside", resource],
    queryFn: () => call(client.GET("/api/v1/lookup/prefix", { params: { query: { resource } } })),
    enabled: on,
    staleTime: 300_000,
  });
  return { on, found };
};

/** The page about a route says in one line whether the internet agrees with it. */
export function OutsideLine({ resource, ours }: { resource: string; ours: Ours | undefined }) {
  const { on, found } = useOutside(resource);
  const world = combine(found.data?.items ?? []);
  const strange = strangers(world, ours);
  const as = useASLabels(strange);
  if (!on) return null;
  if (found.isPending)
    return (
      <section aria-label="On the internet">
        <p className="hint">On the internet</p>
        <p className="quiet">Asking how the internet sees it…</p>
      </section>
    );
  if (world === undefined) return null;
  const v = verdict(world, ours, as);
  return (
    <section aria-label="On the internet">
      <p className="hint">On the internet</p>
      <p>
        <Status tone={v.tone}>{v.text}</Status>
      </p>
      <p>
        <button
          type="button"
          className="link"
          onClick={() => document.getElementById("outside")?.scrollIntoView({ block: "start" })}
        >
          Compare
        </button>
      </p>
    </section>
  );
}

/** Your routes and those of the internet, side by side. */
function Compared({ world, ours }: { world: World; ours: Ours | undefined }) {
  const as = useASLabels([...world.origins, ...(ours?.origins ?? [])]);
  const names = (list: number[]) => list.map(as).join(" and ");
  const rows: { what: string; here: string; there: string }[] = [
    { what: "Prefix", here: ours?.prefixes.join(", ") ?? "", there: world.prefixes.join(", ") },
    {
      what: "Origin",
      here: ours === undefined ? "" : ours.origins.length > 0 ? names(ours.origins) : ours.inside ? "Your network" : "",
      there: names(world.origins) || "Nobody",
    },
    { what: "Seen by", here: ours === undefined ? "" : plural(ours.routers, "router"), there: seenBy(world) },
    { what: "AS path length", here: ours === undefined ? "" : span(ours.lengths), there: span(world.lengths) },
  ];
  if (world.parts.length > 0) {
    const more = world.parts.length - 5;
    rows.push({
      what: "Announced in parts",
      here: "",
      there:
        world.parts
          .slice(0, 5)
          .map((p) => `${p.prefix ?? ""} by AS${p.asn}`)
          .join(", ") + (more > 0 ? ` and ${more} more` : ""),
    });
  }
  return (
    <Table
      label="Your routers and the internet"
      rows={rows}
      id={(r) => r.what}
      columns={[
        { head: "", cell: (r) => <strong>{r.what}</strong> },
        ...(ours === undefined ? [] : [{ head: "Your routers", cell: (r: (typeof rows)[number]) => r.here }]),
        { head: "Internet", cell: (r) => r.there },
      ]}
    />
  );
}

const Share = ({ n, of }: { n: number; of: number }) =>
  n === 0 ? (
    <span className="quiet">None</span>
  ) : (
    <span className="heat" style={{ "--share": n / of } as CSSProperties}>
      {count(n)} <span className="hint">{percent(n / of)}</span>
    </span>
  );

/** Which networks carry it into its origin: for your routers, and for everybody else. */
function Entrances({ world, ours }: { world: World; ours: Ours | undefined }) {
  const { rows, more, total } = entrances(world, ours);
  const as = useASLabels(world.origins);
  const own = rows.reduce((n, r) => n + r.here, 0);
  if (rows.length === 0) return null;
  return (
    <section aria-label="How traffic gets there">
      <h3>The last network before {world.origins.length === 1 ? world.origins.map(as).join("") : "the origin"}</h3>
      <p className="hint">
        Traffic enters the origin through these networks.
        {own > 0 && " Those that your routers use come first. It is normal that others use different ones."}
      </p>
      <Table
        label="Last networks"
        rows={rows}
        id={(r) => String(r.asn ?? "direct")}
        columns={[
          { head: "Network", cell: (r) => (r.asn === undefined ? "Straight from the origin" : <AS n={r.asn} />) },
          ...(own === 0
            ? []
            : [
                {
                  head: "Your routers",
                  num: true,
                  sort: (r: Entrance) => r.here,
                  cell: (r: Entrance) => <Share n={r.here} of={own} />,
                },
              ]),
          {
            head: "Vantage points",
            num: true,
            sort: (r) => r.there,
            cell: (r) => <Share n={r.there} of={total} />,
          },
        ]}
      />
      {more > 0 && <p className="hint">And {plural(more, "more network")} that fewer vantage points use.</p>}
    </section>
  );
}

function PathsOutside({ world, ours }: { world: World; ours: Ours | undefined }) {
  if (world.paths.length === 0) return null;
  const joined = world.paths.map((x) => ({ ...x, joins: joins(x.as_path, ours) }));
  const same = joined.filter((x) => x.joins !== undefined).length;
  const comparable = (ours?.paths.length ?? 0) > 0;
  return (
    <details>
      <summary>
        {plural(world.paths.length, "path")} from all over the world
        {comparable && `, ${count(same)} of them end like one of yours`}
      </summary>
      <Table
        label="Paths from outside"
        rows={joined}
        id={(x) => `${x.source} ${x.collector} ${x.peer} ${x.as_path}`}
        find={(x) => `${x.source} ${x.collector} ${x.location ?? ""} ${x.as_path}`}
        columns={[
          { head: "Seen from", sort: (x) => x.location ?? x.collector, cell: (x) => x.location ?? x.collector },
          { head: "AS path", cell: (x) => <PathCell path={x.as_path} /> },
          ...(comparable
            ? [
                {
                  head: "Like yours",
                  sort: (x: (typeof joined)[number]) => (x.joins === undefined ? 0 : 1),
                  cell: (x: (typeof joined)[number]) =>
                    x.joins === undefined ? (
                      <span className="quiet">No</span>
                    ) : (
                      <Status tone="good">From AS{x.joins} on</Status>
                    ),
                },
              ]
            : []),
          { head: "Seen by", cell: (x) => <span className="addr">{x.peer}</span> },
          { head: "Source", sort: (x) => x.source, cell: (x) => x.source },
        ]}
      />
    </details>
  );
}

/** What sources outside say about a prefix. Shows nothing while all of them are off. */
export function Outside({ resource, ours, past }: { resource: string; ours: Ours | undefined; past: boolean }) {
  const admin = useCan("admin");
  const { on, found } = useOutside(resource);
  if (!on || found.data?.items.length === 0) return null;
  return (
    <section id="outside" aria-label="Seen from outside">
      <div className="head">
        <h2>Seen from outside</h2>
        <p>
          {past ? "Outside sources tell how it is now, not how it was then. " : "Outside sources, not your routers. "}
          {admin && (
            <Link to="/admin/$part" params={{ part: "sources" }}>
              Choose sources
            </Link>
          )}
        </p>
      </div>
      <Load of={found}>
        {(l) => {
          if (l.items.every((a) => a.state === "refused"))
            return <p className="quiet">Not looked up. {l.items[0]?.problem}</p>;
          const world = combine(l.items);
          return (
            <>
              {world !== undefined && (
                <>
                  <Compared world={world} ours={ours} />
                  <Entrances world={world} ours={ours} />
                  <PathsOutside world={world} ours={ours} />
                </>
              )}
              <div className="multiples">
                {l.items.map((a) => (
                  <One key={a.source} of={a} />
                ))}
              </div>
            </>
          );
        }}
      </Load>
    </section>
  );
}
