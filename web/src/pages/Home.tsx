import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { call, client } from "../lib/api";
import { familyName, kindName } from "../lib/bgp";
import { ago, bytes, clock, count, day, plural } from "../lib/format";
import { Counted, Load, Status, Table } from "../ui/base";
import { overviewQuery } from "../lib/queries";
import { term } from "../lib/scope";
import { useAccess } from "../lib/session";
import { Lines } from "../ui/Chart";
import { LookupButton } from "../ui/LookupForm";
import { SearchBox } from "../ui/SearchBox";
import { tone } from "./Anomalies";
import { WaitingCollectors } from "./CollectorList";

const EXAMPLES = [
  ["1.1.1.1", "an address"],
  ["AS13335", "everything an AS originates or carries"],
  ["community:no-export", "a community"],
  ["table:evpn type:5", "IP prefixes in EVPN"],
  ["table:vpn within:10.0.0.0/8", "private networks inside VPNs"],
] as const;

const RANK = ["critical", "warning", "info"];

export function Home() {
  const { full } = useAccess();
  return full ? <Overview /> : <Lookup />;
}

const Ask = () => (
  <div className="ask-row">
    <SearchBox large />
    <LookupButton words />
  </div>
);

/** The start page for people who see only a part. */
function Lookup() {
  const { global, vrfs, search } = useAccess();
  return (
    <section className="ask">
      <h1>Where does it go?</h1>
      <p>Enter an IP address or a prefix to see how the routers reach it and where the traffic leaves.</p>
      <Ask />
      <ul className="examples">
        {global && (
          <li>
            <Link to="/reach" search={{ address: "1.1.1.1" }}>
              1.1.1.1
            </Link>{" "}
            <span className="hint">in the global table</span>
          </li>
        )}
        {vrfs.slice(0, 20).map((v) => (
          <li key={v}>
            {search ? (
              <Link to="/search" search={{ q: term("vrf", v) }}>
                {term("vrf", v)}
              </Link>
            ) : (
              <Link to="/reach" search={{ address: "10.1.2.3", vrf: v }}>
                {term("vrf", v)} 10.1.2.3
              </Link>
            )}{" "}
            <span className="hint">{search ? "every route of this VRF" : "an address in this VRF"}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}

function Overview() {
  const overview = useQuery(overviewQuery);
  const churn = useQuery({
    queryKey: ["churn", "home"],
    queryFn: () =>
      call(
        client.GET("/api/v1/analytics/churn", {
          params: { query: { from: new Date(Date.now() - 3_600_000).toISOString(), points: 60 } },
        }),
      ),
  });
  const problems = useQuery({
    queryKey: ["anomalies", "open", 6],
    queryFn: () => call(client.GET("/api/v1/anomalies", { params: { query: { status: "open", limit: 6 } } })),
  });
  return (
    <>
      <WaitingCollectors />
      <section className="ask">
        <h1>Where does it go?</h1>
        <p>Enter a destination to see how every router reaches it and where the traffic leaves.</p>
        <Ask />
        <ul className="examples">
          {EXAMPLES.map(([q, what]) => (
            <li key={q}>
              {q === "1.1.1.1" ? (
                <Link to="/reach" search={{ address: q }}>
                  {q}
                </Link>
              ) : (
                <Link to="/search" search={{ q }}>
                  {q}
                </Link>
              )}{" "}
              <span className="hint">{what}</span>
            </li>
          ))}
        </ul>
      </section>
      <div className="columns uneven">
        <section>
          <h2>Changes in the last hour</h2>
          <Load of={churn}>
            {(c) => (
              <Lines
                label="Route changes in the last hour"
                unit="per minute"
                times={c.items.map((p) => p.time)}
                series={[
                  { name: "Announced", color: "var(--series-1)", values: c.items.map((p) => p.announces) },
                  { name: "Withdrawn", color: "var(--series-2)", values: c.items.map((p) => p.withdraws) },
                ]}
              />
            )}
          </Load>
          <h2>Tables</h2>
          <Load of={overview}>
            {(o) => (
              <>
                {o.degraded.length > 0 && <p className="hint">Counts return with the route database.</p>}
                <Table
                  label="Routes by address family"
                  rows={o.families}
                  id={(f) => f.family}
                  columns={[
                    {
                      head: "Family",
                      cell: (f) => (
                        <Link to="/search" search={{ q: `family:${f.family}` }}>
                          {familyName(f.family)}
                        </Link>
                      ),
                    },
                    { head: "Destinations", num: true, cell: (f) => count(f.destinations) },
                    { head: "Paths", num: true, cell: (f) => count(f.paths) },
                    { head: "Views", num: true, cell: (f) => count(f.peers) },
                  ]}
                />
                {o.counted_at !== undefined && <Counted at={o.counted_at} />}
                {o.history.events > 0 && (
                  <p className="hint">
                    {count(o.history.events)} recorded changes since {day(o.history.oldest)} {clock(o.history.oldest)}{" "}
                    UTC, in {bytes(o.history.bytes)}.
                  </p>
                )}
              </>
            )}
          </Load>
        </section>
        <section>
          <h2>Needs attention</h2>
          <Load of={overview}>
            {(o) => (
              <ul className="plain">
                <li>
                  <Status tone={o.peers_down > 0 ? "critical" : "good"}>
                    <Link to="/network">
                      {o.peers_down > 0
                        ? `${plural(o.peers_down, "session")} down, ${o.peers_up} up`
                        : `${plural(o.peers_up, "session")} up`}
                    </Link>
                  </Status>
                </li>
                <li>
                  <Status tone={o.collectors_offline > 0 ? "critical" : "good"}>
                    <Link to="/network">
                      {o.collectors_offline > 0
                        ? `${plural(o.collectors_offline, "collector")} offline`
                        : `${plural(o.collectors_online, "collector")} online`}
                    </Link>
                  </Status>
                </li>
              </ul>
            )}
          </Load>
          <Load of={problems}>
            {(p) => (
              <ul className="plain">
                {p.items
                  .toSorted((a, b) => RANK.indexOf(a.severity) - RANK.indexOf(b.severity))
                  .map((a) => (
                    <li key={a.id}>
                      <Status tone={tone(a.severity)}>
                        <Link to="/anomalies">{a.title}</Link>
                      </Status>
                      <p className="hint">
                        {kindName(a.kind)}, {ago(a.last_seen)}
                      </p>
                    </li>
                  ))}
                {p.items.length === 0 && <li className="hint">No open anomalies.</li>}
              </ul>
            )}
          </Load>
        </section>
      </div>
    </>
  );
}
