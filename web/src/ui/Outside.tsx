import { PathCell } from "./PathCell";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { call, client, type SourceAnswer } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { plural, stamp } from "../lib/format";
import { sourcesQuery } from "../lib/queries";
import { useCan } from "../lib/session";
import { Load, Status, Table } from "./base";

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

function One({ of: a, origins }: { of: SourceAnswer; origins: number[] }) {
  const p = a.prefix;
  const as = useASLabels([
    ...(p?.origins ?? []).map((o) => o.asn),
    ...(p?.more_specific ?? []).slice(0, 5).map((o) => o.asn),
  ]);
  const strange = (p?.origins ?? []).filter((o) => origins.length > 0 && !origins.includes(o.asn));
  return (
    <section>
      <h3>{a.title}</h3>
      {a.state !== "answered" && (
        <p className="quiet">
          {PROBLEM[a.state]} {a.problem}
        </p>
      )}
      {p?.routing === true && (
        <>
          <p>
            {p.origins.length === 0
              ? `Nobody announces ${p.prefix}.`
              : `${p.prefix} comes from ${p.origins.map((o) => as(o.asn)).join(" and ")}.`}{" "}
            {p.total > 0 && `${p.seeing} of ${p.total} vantage points see it.`}
            {p.total === 0 && p.seeing > 0 && `${plural(p.seeing, "vantage point")} see it.`}
            {p.first_seen !== undefined && ` First seen ${stamp(p.first_seen).slice(0, 11)}.`}
          </p>
          {strange.length > 0 && (
            <p>
              <Status tone="warning">
                Your routers know another origin than {strange.map((o) => as(o.asn)).join(" and ")}
              </Status>
            </p>
          )}
          {p.more_specific.length > 0 && (
            <p>
              Parts of it are announced too:{" "}
              {p.more_specific
                .slice(0, 5)
                .map((m) => `${m.prefix ?? ""} by ${as(m.asn)}`)
                .join(", ")}
              {p.more_specific.length > 5 && ` and ${p.more_specific.length - 5} more`}.
            </p>
          )}
        </>
      )}
      {p !== undefined && p.facts.length > 0 && <Facts list={p.facts} />}
      {a.as !== undefined && (
        <>
          <p>{a.as.name}</p>
          <Facts list={a.as.facts} />
        </>
      )}
      {p !== undefined && p.paths.length > 0 && (
        <details>
          <summary>{plural(p.paths.length, "different path")} from outside</summary>
          <Table
            label={`Paths from ${a.title}`}
            rows={p.paths}
            id={(x) => `${x.collector} ${x.peer} ${x.as_path}`}
            find={(x) => `${x.collector} ${x.location ?? ""} ${x.as_path}`}
            columns={[
              { head: "AS path", cell: (x) => <PathCell path={x.as_path} /> },
              { head: "Collector", sort: (x) => x.collector, cell: (x) => x.collector },
              { head: "Location", sort: (x) => x.location ?? "", cell: (x) => x.location },
              { head: "Seen by", cell: (x) => <span className="addr">{x.peer}</span> },
            ]}
          />
        </details>
      )}
    </section>
  );
}

/** What sources outside say about a prefix or an AS. Shows nothing while all of them are off. */
export function Outside({ resource, asn, origins = [] }: { resource?: string; asn?: number; origins?: number[] }) {
  const admin = useCan("admin");
  const sources = useQuery(sourcesQuery);
  const on = (sources.data?.policy.enabled.length ?? 0) > 0;
  const found = useQuery({
    queryKey: ["outside", resource ?? asn],
    queryFn: () =>
      asn === undefined
        ? call(client.GET("/api/v1/lookup/prefix", { params: { query: { resource: resource ?? "" } } }))
        : call(client.GET("/api/v1/lookup/as/{asn}", { params: { path: { asn } } })),
    enabled: on,
    staleTime: 300_000,
  });
  if (!on || found.data?.items.length === 0) return null;
  return (
    <section>
      <div className="head">
        <h2>Seen from outside</h2>
        <p>
          Outside sources, not your routers.{" "}
          {admin && (
            <Link to="/admin/$part" params={{ part: "sources" }}>
              Choose sources
            </Link>
          )}
        </p>
      </div>
      <Load of={found}>
        {(l) =>
          l.items.every((a) => a.state === "refused") ? (
            <p className="quiet">Not looked up. {l.items[0]?.problem}</p>
          ) : (
            <div className="multiples">
              {l.items.map((a) => (
                <One key={a.source} of={a} origins={origins} />
              ))}
            </div>
          )
        }
      </Load>
    </section>
  );
}
