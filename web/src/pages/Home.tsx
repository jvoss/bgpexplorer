import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { call, client } from "../lib/api";
import { familyName, kindName } from "../lib/bgp";
import { ago, bytes, clock, count, day, plural } from "../lib/format";
import { Load, Status, Table } from "../ui/base";
import { SearchBox } from "../ui/Shell";
import { tone } from "./Anomalies";

const EXAMPLES = [
  ["1.1.1.1", "an address"],
  ["AS13335", "everything an AS originates or carries"],
  ["community:no-export", "a community"],
  ["family:l2vpn-evpn type:2", "MAC addresses in EVPN"],
  ["within:10.0.0.0/8 family:vpnv4", "private space inside VPNs"],
] as const;

export function Home() {
  const overview = useQuery({
    queryKey: ["overview"],
    queryFn: () => call(client.GET("/api/v1/overview")),
    refetchInterval: 10_000,
  });
  const problems = useQuery({
    queryKey: ["anomalies", "open", 6],
    queryFn: () => call(client.GET("/api/v1/anomalies", { params: { query: { status: "open", limit: 6 } } })),
    refetchInterval: 10_000,
  });
  return (
    <>
      <section className="ask">
        <h1>Where does it go?</h1>
        <p>Enter a destination to see how every router reaches it and where the traffic leaves.</p>
        <SearchBox initial="" focus />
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
      <div className="columns">
        <section>
          <h2>Tables</h2>
          <Load of={overview}>
            {(o) => (
              <>
                <Table
                  label="Routes by address family"
                  rows={o.families}
                  id={(f) => f.family}
                  columns={[
                    {
                      head: "Family",
                      cell: (f) => (
                        <Link to="/search" search={{ q: "", family: f.family }}>
                          {familyName(f.family)}
                        </Link>
                      ),
                    },
                    { head: "Destinations", num: true, cell: (f) => count(f.destinations) },
                    { head: "Paths", num: true, cell: (f) => count(f.paths) },
                    { head: "Views", num: true, cell: (f) => count(f.peers) },
                  ]}
                />
                <p className="hint">
                  {count(o.history.events)} recorded changes since {day(o.history.oldest)} {clock(o.history.oldest)}{" "}
                  UTC, in {bytes(o.history.bytes)}.
                </p>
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
                {p.items.map((a) => (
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
