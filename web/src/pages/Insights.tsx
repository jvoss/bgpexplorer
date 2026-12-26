import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { type ComponentType, type CSSProperties, type SubmitEvent, useId, useState } from "react";
import { call, client, type Neighborhood, type OwnPrefix, type PeeringCandidate, query } from "../lib/api";
import { familyName, RPKI, type Tone } from "../lib/bgp";
import { ago, count, plural } from "../lib/format";
import { useRowSize } from "../lib/rows";
import { one, term } from "../lib/scope";
import { useCan } from "../lib/session";
import { Choice, Counted, Empty, Field, Finder, Load, Notice, Status, Table } from "../ui/base";
import { Bars } from "../ui/Chart";
import { AS, Find, RouteLink } from "../ui/route";
import { useNames } from "../ui/Suggest";

const SHOW = ["valid", "invalid", "not-found", "unknown", "loose"] as const;
type Show = (typeof SHOW)[number];
const LOOSE: { name: string; tone: Tone } = { name: "ROA too loose", tone: "warning" };

function OwnPrefixes() {
  const [q, setQ] = useState("");
  const [show, setShow] = useState<Show | "">("");
  const [page, setPage] = useState(0);
  const [size] = useRowSize();
  const own = useQuery({
    queryKey: ["own-prefixes", q, show, page, size],
    queryFn: () =>
      call(
        client.GET("/api/v1/insights/own-prefixes", {
          params: { query: { ...query({ q, show: one(show, SHOW) }), skip: page * size, limit: size } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  const from = (o: { networks: { first: number; last: number }[] }) =>
    o.networks.map((n) => (n.first === n.last ? `AS${n.first}` : `AS${n.first} to AS${n.last}`)).join(", ");
  return (
    <section>
      <div className="head">
        <h2>Your prefixes</h2>
        <p>What your networks announce, and whether RPKI protects it against others who announce it too.</p>
      </div>
      <Load of={own}>
        {(o) => {
          const all = o.valid + o.invalid + o.not_found + o.unknown;
          const pick: [Show | "", string][] = [
            ["", `All ${count(all)}`],
            ["valid", `Valid ${count(o.valid)}`],
            ["invalid", `Invalid ${count(o.invalid)}`],
            ["not-found", `No ROA ${count(o.not_found)}`],
            ["loose", `Too loose ${count(o.loose)}`],
          ];
          return (
            <>
              <Counted at={o.counted_at} />
              {o.invalid > 0 && (
                <Notice tone="critical">
                  {plural(o.invalid, "prefix is", "prefixes are")} RPKI invalid. Many networks drop such routes, so
                  parts of the internet may not reach {o.invalid === 1 ? "it" : "them"}.
                </Notice>
              )}
              {o.unknown > 0 && (
                <Notice tone="info">No RPKI data is loaded, so nothing can be checked. Set BGPX_RPKI_SOURCE.</Notice>
              )}
              <div className="filters">
                <Finder
                  label="Prefix, address or AS"
                  value={q}
                  onChange={(v) => {
                    setQ(v);
                    setPage(0);
                  }}
                />
                <Choice
                  label="Protection"
                  value={show}
                  options={pick}
                  onChange={(v) => {
                    setShow(v);
                    setPage(0);
                  }}
                />
              </div>
              {o.total === 0 ? (
                <Empty title={all === 0 && q === "" ? "Nothing of yours is announced" : "Nothing matches"} />
              ) : (
                <Table<OwnPrefix>
                  label="Your prefixes"
                  rows={o.items}
                  id={(p) => p.prefix}
                  pages={{
                    first: page * size + 1,
                    shown: o.items.length,
                    total: o.total,
                    back: page > 0 ? () => setPage(page - 1) : undefined,
                    next: (page + 1) * size < o.total ? () => setPage(page + 1) : undefined,
                  }}
                  columns={[
                    { head: "Prefix", cell: (p) => <RouteLink route={{ family: p.family, nlri: p.prefix }} /> },
                    {
                      head: "Protection",
                      cell: (p) => {
                        const s = p.state === "valid" && p.loose !== undefined ? LOOSE : (RPKI[p.state] ?? LOOSE);
                        return <Status tone={s.tone}>{s.name}</Status>;
                      },
                    },
                    {
                      head: "What to do",
                      wide: true,
                      cell: (p) => <Advice of={p} />,
                    },
                    {
                      head: "Origin",
                      cell: (p) => p.origins.map((n) => <AS key={n} n={n} q={`origin:${n}`} />),
                    },
                    { head: "Routers", num: true, cell: (p) => count(p.routers) },
                    { head: "Since", cell: (p) => ago(p.since) },
                  ]}
                />
              )}
              <p className="hint">
                Yours: {from(o) || "no AS yet"}. Mark networks as your own under <Link to="/as-names">AS names</Link> to
                change that. Private addresses and prefixes too long for the internet are left out.
              </p>
            </>
          );
        }}
      </Load>
    </section>
  );
}

function Advice({ of: p }: { of: OwnPrefix }) {
  if (p.state === "invalid")
    return (
      <>
        Fix the ROA for {p.roas.map((r) => `${r.prefix} up to /${r.max_length}, AS${r.asn}`).join("; ")}, or stop
        announcing this
      </>
    );
  if (p.state === "not-found") return <>Create a ROA for AS{p.origins[0]}</>;
  if (p.loose !== undefined)
    return <>Limit {p.loose} to what you announce, or anybody can announce the rest in your name</>;
  return <span className="quiet">Nothing</span>;
}

const NET = [
  ["ipv4-unicast", "IPv4"],
  ["ipv6-unicast", "IPv6"],
] as const;
type Net = (typeof NET)[number][0];

const Share = ({ of }: { of: number }) => (
  <span className="heat" style={{ "--share": of } as CSSProperties}>
    {of > 0 && of < 0.01 ? "<1%" : `${Math.round(of * 100)}%`}
  </span>
);

function NeighborNetworks() {
  const [family, setFamily] = useState<Net>("ipv4-unicast");
  const list = useQuery({
    queryKey: ["neighborhood", family],
    queryFn: () => call(client.GET("/api/v1/insights/neighbors", { params: { query: { family } } })),
    placeholderData: keepPreviousData,
  });
  return (
    <section>
      <div className="head">
        <h2>Neighbor networks</h2>
        <p>What each transit, peer and customer brings you, and how much depends on it alone.</p>
      </div>
      <div className="filters">
        <Choice label="Table" value={family} options={NET} onChange={setFamily} />
      </div>
      <Load of={list}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No route from another network in this table" />
          ) : (
            <>
              <Counted at={l.counted_at} />
              <Table<Neighborhood>
                label="Neighbor networks"
                rows={l.items}
                id={(n) => n.asn}
                find={(n) => `AS${n.asn}`}
                columns={[
                  { head: "Network", sort: (n) => n.asn, cell: (n) => <AS n={n.asn} q={`neighbor:${n.asn}`} /> },
                  { head: "Destinations", num: true, sort: (n) => n.destinations, cell: (n) => count(n.destinations) },
                  { head: "Only through it", num: true, sort: (n) => n.only, cell: (n) => count(n.only) },
                  {
                    head: "Dependence",
                    num: true,
                    sort: (n) => n.only / n.destinations,
                    cell: (n) => <Share of={n.only / n.destinations} />,
                  },
                  { head: "Its own", num: true, sort: (n) => n.originated, cell: (n) => count(n.originated) },
                  {
                    head: "AS path length",
                    num: true,
                    sort: (n) => n.path_length,
                    cell: (n) => n.path_length.toFixed(1),
                  },
                  { head: "Routers", num: true, sort: (n) => n.routers, cell: (n) => count(n.routers) },
                  {
                    head: "Without it",
                    cell: (n) => (
                      <Link to="/insights/$part" params={{ part: "what-if" }} search={{ asn: String(n.asn) }}>
                        What if
                      </Link>
                    ),
                  },
                ]}
              />
            </>
          )
        }
      </Load>
      <p className="hint">
        Dependence is the share of its destinations for which no router reports a path through another neighbor.
      </p>
    </section>
  );
}

function WhatIf() {
  const { router, asn } = useSearch({ from: "/insights/$part" });
  const navigate = useNavigate();
  const [kind, setKind] = useState<"router" | "asn">(asn === undefined ? "router" : "asn");
  const [text, setText] = useState(router ?? asn ?? "");
  const names = useId();
  const routers = useNames("router", kind === "router" ? text : "");
  const asked = router !== undefined || asn !== undefined;
  const result = useQuery({
    queryKey: ["what-if", router, asn],
    queryFn: () =>
      call(
        client.GET("/api/v1/insights/what-if", {
          params: { query: router === undefined ? { asn: Number(asn) } : { router } },
        }),
      ),
    enabled: asked,
    placeholderData: keepPreviousData,
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    const v = text.trim();
    void navigate({
      to: "/insights/$part",
      params: { part: "what-if" },
      search: kind === "router" ? { router: v } : { asn: v.replace(/^as/i, "") },
    });
  };
  const gone = router ?? `AS${asn ?? ""}`;
  return (
    <section>
      <div className="head">
        <h2>What if</h2>
        <p>Before you shut something down: which destinations move, where to, and which are lost.</p>
      </div>
      <form className="filters" onSubmit={submit}>
        <Choice
          label="What goes away"
          value={kind}
          options={[
            ["router", "A router"],
            ["asn", "A network"],
          ]}
          onChange={(k) => {
            setKind(k);
            setText("");
          }}
        />
        <Field label={kind === "router" ? "Router" : "AS number"}>
          {(id) => (
            <input
              id={id}
              list={kind === "router" ? names : undefined}
              value={text}
              required
              spellCheck={false}
              autoComplete="off"
              placeholder={kind === "router" ? routers[0] : "3356"}
              pattern={kind === "router" ? undefined : "([aA][sS])?[0-9]+"}
              onChange={(e) => setText(e.target.value)}
            />
          )}
        </Field>
        <datalist id={names}>
          {routers.map((r) => (
            <option key={r} value={r} />
          ))}
        </datalist>
        <button type="submit" className="primary">
          Show what happens
        </button>
      </form>
      {asked && (
        <Load of={result}>
          {(w) =>
            w.outcomes.length === 0 ? (
              <Empty title={`Nothing depends on ${gone}`}>
                <p>No other router reports a path through it.</p>
              </Empty>
            ) : (
              <>
                <h3>Without {gone}</h3>
                <Table
                  label={`Without ${gone}`}
                  rows={w.outcomes}
                  id={(o) => o.family}
                  columns={[
                    { head: "Table", cell: (o) => familyName(o.family) },
                    { head: "Affected", num: true, cell: (o) => count(o.affected) },
                    { head: "Have an equal path", num: true, cell: (o) => count(o.stay) },
                    { head: "Move to a worse path", num: true, cell: (o) => count(o.move) },
                    {
                      head: "No other path known",
                      num: true,
                      cell: (o) => (o.lost === 0 ? "0" : <Status tone="critical">{count(o.lost)}</Status>),
                    },
                  ]}
                />
                {w.hidden && (
                  <p className="hint">
                    Some routers send only their best path, so there may be alternatives that are not visible here.
                    ADD-PATH or BMP shows them.
                  </p>
                )}
                <div className="multiples">
                  {w.outcomes.map((o) => {
                    const to = w.alternatives.filter((a) => a.family === o.family).slice(0, 12);
                    return (
                      <section key={o.family}>
                        <h3>{familyName(o.family)}</h3>
                        {to.length > 0 && (
                          <>
                            <p>Traffic goes to</p>
                            <Bars
                              unit="destinations"
                              rows={to.map((a) => ({
                                key: a.to,
                                label:
                                  router === undefined ? (
                                    <AS n={Number(a.to)} />
                                  ) : routers.includes(a.to) ? (
                                    <Find q={term("router", a.to)}>{a.to}</Find>
                                  ) : (
                                    <Find q={`nh:${a.to}`}>{a.to}</Find>
                                  ),
                                value: a.destinations,
                              }))}
                            />
                          </>
                        )}
                        {o.examples.length > 0 && (
                          <details>
                            <summary>
                              {o.lost > o.examples.length
                                ? `${o.examples.length} of ${count(o.lost)} without another path`
                                : `${plural(o.lost, "destination")} without another path`}
                            </summary>
                            <ul className="names">
                              {o.examples.map((x) => {
                                const [nlri = x, rd] = x.split(" ").toReversed();
                                return (
                                  <li key={x}>
                                    <RouteLink
                                      route={{ family: o.family, nlri, ...(rd === undefined ? {} : { rd }) }}
                                    />
                                  </li>
                                );
                              })}
                            </ul>
                          </details>
                        )}
                      </section>
                    );
                  })}
                </div>
              </>
            )
          }
        </Load>
      )}
    </section>
  );
}

const WHY: Record<string, [title: string, help: string]> = {
  off: ["PeeringDB is not turned on", "It tells who is present at which internet exchange."],
  private: ["This AS number is not public", "Enter the number that you use at internet exchanges."],
  unknown: ["PeeringDB lists no exchange for this AS", "Enter the number that you use at internet exchanges."],
  failed: ["PeeringDB did not answer", "Try again in a few minutes."],
};

function Candidates() {
  const { asn } = useSearch({ from: "/insights/$part" });
  const navigate = useNavigate();
  const admin = useCan("admin");
  const list = useQuery({
    queryKey: ["candidates", asn],
    queryFn: () =>
      call(
        client.GET("/api/v1/insights/peering-candidates", {
          params: { query: asn === undefined ? {} : { asn: Number(asn) } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  return (
    <section>
      <div className="head">
        <h2>Peering candidates</h2>
        <p>Networks you reach through others although you meet them at an internet exchange.</p>
      </div>
      <div className="filters">
        <Finder
          label="Your AS number"
          value={asn ?? ""}
          {...(list.data !== undefined && list.data.asn > 0 && { placeholder: String(list.data.asn) })}
          onChange={(v) => {
            const n = v.replace(/^as/i, "");
            if (n === "" || /^\d+$/.test(n))
              void navigate({ to: ".", search: n === "" ? {} : { asn: n }, replace: true });
          }}
        />
      </div>
      <Load of={list}>
        {(c) => {
          const why = WHY[c.state];
          if (why !== undefined)
            return (
              <Empty title={why[0]}>
                <p>
                  {why[1]}{" "}
                  {c.state === "off" &&
                    (admin ? (
                      <Link to="/admin/$part" params={{ part: "sources" }}>
                        Choose sources
                      </Link>
                    ) : (
                      "An administrator can turn it on."
                    ))}
                </p>
              </Empty>
            );
          if (c.items.length === 0) return <Empty title="You already have a session with everybody you meet" />;
          return (
            <>
              <p>
                AS{c.asn} is at {plural(c.exchanges, "exchange")}. These networks are there too:
              </p>
              <Table<PeeringCandidate>
                label="Peering candidates"
                rows={c.items}
                id={(x) => x.asn}
                find={(x) => `AS${x.asn} ${x.policy ?? ""} ${x.exchanges.join(" ")}`}
                columns={[
                  { head: "Network", sort: (x) => x.asn, cell: (x) => <AS n={x.asn} /> },
                  {
                    head: "Destinations through it",
                    num: true,
                    sort: (x) => x.destinations,
                    cell: (x) => count(x.destinations),
                  },
                  { head: "Its own", num: true, sort: (x) => x.originated, cell: (x) => count(x.originated) },
                  { head: "Peering policy", sort: (x) => x.policy ?? "", cell: (x) => x.policy ?? "" },
                  {
                    head: "Where you meet",
                    wide: true,
                    sort: (x) => x.exchanges.length,
                    cell: (x) =>
                      x.exchanges.length > 3
                        ? `${x.exchanges.slice(0, 3).join(", ")} and ${x.exchanges.length - 3} more`
                        : x.exchanges.join(", "),
                  },
                ]}
              />
              <p className="hint">
                Destinations are counted, not traffic. A peer usually sends you its own routes and those of its
                customers, not everything that is behind it.
              </p>
            </>
          );
        }}
      </Load>
    </section>
  );
}

const PARTS: Record<string, [name: string, page: ComponentType]> = {
  prefixes: ["Your prefixes", OwnPrefixes],
  neighbors: ["Neighbor networks", NeighborNetworks],
  "what-if": ["What if", WhatIf],
  peering: ["Peering candidates", Candidates],
};

export function Insights() {
  const { part } = useParams({ from: "/insights/$part" });
  const Page = PARTS[part]?.[1];
  return (
    <>
      <div className="head">
        <h1>Insights</h1>
      </div>
      <nav className="tabs" aria-label="Insights">
        {Object.entries(PARTS).map(([key, [name]]) => (
          <Link key={key} to="/insights/$part" params={{ part: key }} activeProps={{ "aria-current": "page" }}>
            {name}
          </Link>
        ))}
      </nav>
      {Page === undefined ? <Empty title="This page does not exist" /> : <Page />}
    </>
  );
}
