import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { call, client, query, without, type Destination, type Perspective, type Route, type View } from "../lib/api";
import { BASIS, differences, follow, familyName, RPKI, summarize, viewName } from "../lib/bgp";
import { ago, stamp } from "../lib/format";
import { Empty, Load, Notice, SelectField, Status, Table } from "../ui/base";
import { Anatomy, ASPath } from "../ui/route";
import { Scrubber } from "../ui/Scrubber";
import { Strands } from "../ui/Strands";

const LIVE = 5_000;

export function Reach() {
  const { address, vrf, family, nlri, rd, router, at } = useSearch({ from: "/reach" });
  const navigate = useNavigate({ from: "/reach" });
  const target = address === undefined ? { family, nlri, rd } : { address, vrf };
  const known = address !== undefined || nlri !== undefined;
  const reach = useQuery({
    queryKey: ["reach", target, at],
    queryFn: () => call(client.GET("/api/v1/routes/routers", { params: { query: query({ ...target, at }) } })),
    placeholderData: keepPreviousData,
    refetchInterval: at === undefined ? LIVE : false,
    enabled: known,
  });
  const vrfs = useQuery({ queryKey: ["vrfs"], queryFn: () => call(client.GET("/api/v1/vrfs")) });
  if (!known) return <Empty title="Search for an address or a prefix to start" />;
  const select = (r: string) =>
    void navigate({ search: (s) => ({ ...s, router: r }), replace: true, resetScroll: false });
  return (
    <>
      <div className="head">
        <h1 className="addr destination">{address ?? nlri}</h1>
        {family !== undefined && (
          <p>
            {familyName(family)}
            {rd !== undefined && `, distinguisher ${rd}`}
          </p>
        )}
        {address !== undefined && (vrfs.data?.items.length ?? 0) > 0 && (
          <SelectField
            label="Routing table"
            value={vrf ?? ""}
            options={[["", "Global"], ...(vrfs.data?.items ?? []).map((v) => [v.name, `VRF ${v.name}`] as const)]}
            onChange={(v) =>
              void navigate({
                search: v === "" ? { address, ...(at && { at }) } : { address, vrf: v, ...(at && { at }) },
              })
            }
          />
        )}
      </div>
      <Load of={reach}>
        {(p) => (
          <Answer
            of={p}
            router={router}
            at={at}
            select={select}
            vrfs={vrfs.data?.items ?? []}
            text={address ?? nlri ?? ""}
          />
        )}
      </Load>
    </>
  );
}

interface AnswerProps {
  of: Perspective;
  router: string | undefined;
  at: string | undefined;
  select: (r: string) => void;
  vrfs: Parameters<typeof Anatomy>[0]["vrfs"];
  text: string;
}

function Answer({ of, router, at, select, vrfs, text }: AnswerProps) {
  const chosen = of.routers.find((r) => r.router === router);
  const view =
    chosen ??
    of.routers.find((r) => r.router === of.exits[0]?.routers[0] && r.selected.length > 0) ??
    of.routers.find((r) => r.selected.length > 0);
  const route = view?.selected[0];
  const routed = of.exits.some((g) => g.exit.kind !== "no-route");
  return (
    <>
      <p className="verdict">{summarize(of.exits)}</p>
      {!routed && (
        <Empty title={at === undefined ? "Nothing to draw" : "Nothing to draw at that time"}>
          <p>
            The destination may be in a VPN.{" "}
            <Link to="/search" search={query({ q: text, at })}>
              Search every table for {text}
            </Link>
          </p>
        </Empty>
      )}
      {routed && <Strands of={of} selected={chosen?.router} shown={view?.router} onSelect={select} />}
      {route !== undefined && <History route={route} at={at} />}
      {view !== undefined && routed && <Decision view={view} />}
      {route !== undefined && view !== undefined && <Details route={route} view={view} at={at} vrfs={vrfs} />}
    </>
  );
}

function Decision({ view }: { view: View }) {
  const basis = BASIS[view.basis];
  // Over plain BGP a router shows its choice, not what it chose from.
  const received = view.candidates.length > 1 || view.candidates.some((c) => c.route.source === "bmp");
  return (
    <section>
      <h2>How {view.router} decides</h2>
      <p>
        {basis.help}. {follow(view)}
      </p>
      {!view.up && <Notice tone="warning">The session with this router is down. This is the last known state.</Notice>}
      {received && (
        <Table
          label={`Paths ${view.router} received`}
          rows={view.candidates}
          id={(c) => c.route.id}
          selected={(c) => c.selected}
          columns={[
            {
              head: "Verdict",
              cell: (c) =>
                c.selected ? (
                  <Status tone="good">In use</Status>
                ) : (
                  <span>{c.verdict.best ? "Best received" : "Not used"}</span>
                ),
            },
            { head: "From", cell: (c) => `AS${c.route.peer_as} ${c.route.peer_address}` },
            { head: "Why", wide: true, cell: (c) => (c.selected && c.verdict.best ? "Best path" : c.verdict.reason) },
            { head: "Local pref", num: true, cell: (c) => c.route.local_pref ?? "" },
            { head: "MED", num: true, cell: (c) => c.route.med ?? "" },
            { head: "AS path", wide: true, cell: (c) => <ASPath route={c.route} /> },
          ]}
        />
      )}
      {received && !view.candidates.some((c) => c.selected) && view.selected.length > 0 && (
        <p className="hint">The path in use was learned from inside the network, not from these neighbors.</p>
      )}
      {!received && view.basis === "advertised" && (
        <p className="hint">
          Only the chosen path is visible. Turn on BMP on this router to see the paths it turned down.
        </p>
      )}
      {view.advertised_to.length > 0 && <p>Passed on to {view.advertised_to.join(", ")}.</p>}
    </section>
  );
}

function Details({
  route,
  view,
  at,
  vrfs,
}: {
  route: Route;
  view: View;
  at: string | undefined;
  vrfs: AnswerProps["vrfs"];
}) {
  const key = { family: route.family, nlri: route.nlri, rd: route.rd, at };
  const detail = useQuery({
    queryKey: ["detail", key],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/detail", {
          params: { query: { ...query(key), family: route.family, nlri: route.nlri } },
        }),
      ),
    placeholderData: keepPreviousData,
  });
  const peers = useQuery({ queryKey: ["peers"], queryFn: () => call(client.GET("/api/v1/peers")) });
  return (
    <>
      <section>
        <h2>
          The route on {view.router} <span className="addr">{route.nlri}</span>
        </h2>
        <Anatomy route={route} detail={detail.data} peers={peers.data?.items ?? []} vrfs={vrfs} />
      </section>
      <Load of={detail}>{(d) => <Paths of={d} />}</Load>
    </>
  );
}

function Paths({ of }: { of: Destination }) {
  return (
    <section>
      <h2>Every recorded path</h2>
      {of.origins.length > 0 && (
        <ul className="inline">
          {of.origins.map((o) => {
            const state = RPKI[o.state] ?? { name: o.state, tone: "neutral" as const };
            return (
              <li key={o.asn}>
                AS{o.asn} <Status tone={state.tone}>{state.name}</Status>
                {o.roas.map((r) => (
                  <span key={`${r.prefix}-${r.asn}-${r.max_length}`} className="hint">
                    {" "}
                    AS{r.asn} may announce {r.prefix} up to /{r.max_length}
                  </span>
                ))}
              </li>
            );
          })}
        </ul>
      )}
      <Table
        label="Every recorded path"
        rows={of.paths}
        id={(p) => p.route.id}
        columns={[
          { head: "Router", cell: (p) => p.route.router_name },
          { head: "Seen in", cell: (p) => viewName(p.route) },
          {
            head: "From",
            cell: (p) => (p.route.source === "bmp" && p.route.rib !== "loc-rib" ? `AS${p.route.peer_as}` : ""),
          },
          { head: "Next hop", cell: (p) => <span className="addr">{p.route.next_hop}</span> },
          { head: "AS path", wide: true, cell: (p) => <ASPath route={p.route} /> },
          { head: "Local pref", num: true, cell: (p) => p.route.local_pref ?? "" },
          { head: "Changed", cell: (p) => ago(p.route.changed_at) },
        ]}
      />
    </section>
  );
}

function History({ route, at }: { route: Route; at: string | undefined }) {
  const navigate = useNavigate({ from: "/reach" });
  const { family, nlri, rd } = route;
  const events = useQuery({
    queryKey: ["history", family, nlri, rd],
    queryFn: () => call(client.GET("/api/v1/events", { params: { query: query({ family, nlri, rd, limit: 500 }) } })),
    refetchInterval: LIVE,
    placeholderData: keepPreviousData,
  });
  const go = (t: string | undefined) =>
    void navigate({
      search: (s) => (t === undefined ? without(s, "at") : { ...s, at: t }),
      replace: true,
      resetScroll: false,
    });
  return (
    <section>
      <h2>History</h2>
      <Load of={events}>
        {(e) => {
          const list = e.items.filter((r) => r.kind !== "keyframe");
          return (
            <>
              <Scrubber events={list} at={at} onChange={go} />
              <Versions events={list} go={go} />
            </>
          );
        }}
      </Load>
    </section>
  );
}

/** Describes each change against the state just before it in the same view. */
export function describe(events: Route[]): { event: Route; what: string }[] {
  return events.map((event, i) => {
    const before = events.slice(i + 1).find((e) => e.peer_id === event.peer_id && e.path_id === event.path_id);
    if (event.kind === "withdraw") return { event, what: "Withdrawn" };
    if (before === undefined) return { event, what: "First seen" };
    if (before.kind === "withdraw") return { event, what: "Announced again" };
    const diff = differences(before, event);
    if (diff.length === 0) return { event, what: "Announced again, unchanged" };
    return { event, what: diff.map((d) => `${d.name} from ${d.from} to ${d.to}`).join(". ") };
  });
}

function Versions({ events, go }: { events: Route[]; go: (t: string) => void }) {
  return (
    <details>
      <summary>List the changes</summary>
      <Table
        label="Changes"
        rows={describe(events).slice(0, 100)}
        id={(d) => d.event.id}
        columns={[
          {
            head: "Time",
            cell: ({ event }) => (
              <button type="button" className="link" onClick={() => go(event.time)}>
                {stamp(event.time)}
              </button>
            ),
          },
          { head: "Router", cell: ({ event }) => event.router_name },
          { head: "Seen in", cell: ({ event }) => viewName(event) },
          { head: "What changed", wide: true, cell: ({ what }) => what },
        ]}
      />
    </details>
  );
}
