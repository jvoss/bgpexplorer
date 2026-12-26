import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { call, client, type Fleet, type Found, type ListedRoute, query, type Route } from "../lib/api";
import { routeName } from "../lib/bgp";
import { plural } from "../lib/format";
import { timed } from "../lib/live";
import { useMedia } from "../lib/media";
import { term } from "../lib/scope";
import { useSettled } from "../lib/settled";
import { ticket } from "../lib/ticket";
import { Copy, Dialog, Load } from "./base";
import { Icon } from "./Icon";
import { Inspector } from "./Inspector";
import { byWeight, Points } from "./Points";
import { ASPath, Changed, Communities, Find } from "./route";
import { type Tables, tablesOf, TableTag } from "./TableTag";
import { named, Ways } from "./Ways";

/** Wide enough for the chosen route beside the list. */
export const WIDE = "(min-width: 1280px)";

interface RoutePanelProps {
  row: Tables | ListedRoute | Found;
  at: string | undefined;
  /** The router that the search is about, however it is written. */
  router?: string | undefined;
  /** What happened to it, in place of the attributes in the row. */
  change?: ReactNode;
  onClose: () => void;
}

/** The chosen row of a list: beside the list, or over it where there is no room. */
export function RoutePanel({ row, at, router, change, onClose }: RoutePanelProps) {
  const name = routeName(row.nlri);
  const close = (
    <button type="button" className="square" aria-label="Close" onClick={onClose}>
      <Icon name="close" />
    </button>
  );
  if (!useMedia(WIDE))
    return (
      <Dialog title={name} className="sheet" onClose={onClose}>
        {close}
        <Chosen row={row} at={at} router={router} change={change} />
      </Dialog>
    );
  return (
    <aside className="side" aria-label="Chosen route">
      <div className="side-in">
        <div className="side-head">
          <h2 className="addr">{name}</h2>
          {close}
        </div>
        <Chosen row={row} at={at} router={router} change={change} />
      </div>
    </aside>
  );
}

function Chosen({ row, at, router, change }: Omit<RoutePanelProps, "onClose">) {
  const target = query({ family: row.family, nlri: row.nlri, rd: row.rd });
  // The arrow keys can run through many rows.
  const id = `${row.family} ${row.rd ?? ""} ${row.nlri}`;
  const settled = useSettled(id, 150) === id;
  const [asked, setAsked] = useState<{ id: string; router: string | undefined }>();
  const fleet = useQuery({
    queryKey: ["reach", target, undefined, at],
    queryFn: () => call(client.GET("/api/v1/routes/routers", { params: { query: query({ ...target, at }) } })),
    enabled: settled,
    ...timed(at),
  });
  // A router belongs to the route it was chosen for.
  const shown = asked?.id === id ? asked.router : fleet.data && named(fleet.data, router);
  if (shown !== undefined)
    return (
      <div className="chosen">
        <Back onBack={() => setAsked({ id, router: undefined })} />
        <Inspector key={shown} target={target} router={shown} at={at} routers={fleet.data?.routers ?? []} />
      </div>
    );
  const single = change === undefined && "as_path" in row ? row : undefined;
  return (
    <div className="chosen">
      <Membership of={row} fleet={fleet.data} />
      {change}
      {single !== undefined && <Facts of={single} about={`As ${single.router_name} has it`} />}
      <Load of={fleet}>
        {(f) => (
          <div className="chosen">
            <div className="answer">
              <p>{f.answer.headline}</p>
              <Points of={byWeight(f.answer.points).urgent} />
            </div>
            <div className="actions start">
              <Link className="button primary" to="/reach" search={query({ ...target, at })}>
                Open route
              </Link>
              <Copy text={() => ticket(f.answer, target, at)}>Copy for a ticket</Copy>
            </div>
            <Ways key={id} of={f} onSelect={(router) => setAsked({ id, router })} />
            {byWeight(f.answer.points).rest.length > 0 && (
              <section className="answer" aria-label="Also worth knowing">
                <Points of={byWeight(f.answer.points).rest} />
              </section>
            )}
          </div>
        )}
      </Load>
      {fleet.data === undefined && (
        <div className="actions start">
          <Link className="button primary" to="/reach" search={query({ ...target, at })}>
            Open route
          </Link>
        </div>
      )}
    </div>
  );
}

/** Takes the focus, because the name that was pressed is gone. */
function Back({ onBack }: { onBack: () => void }) {
  const ref = useRef<HTMLButtonElement>(null);
  useEffect(() => ref.current?.focus(), []);
  return (
    <div className="actions start">
      <button type="button" ref={ref} onClick={onBack}>
        All routers
      </button>
    </div>
  );
}

/** In which routing table the route is, and what put it there. */
function Membership({ of, fleet }: { of: Tables; fleet: Fleet | undefined }) {
  const tags = tablesOf(of);
  const [vrf] = fleet?.vrfs ?? [];
  const name = vrf?.name ?? tags.find((t) => t.kind === "vrf")?.name;
  if (name === undefined)
    return (
      <div className="member">
        <TableTag of={of} large />
      </div>
    );
  const others = (fleet?.vrf_count ?? 1) - 1;
  return (
    <div className="member vrf">
      <p className="member-name">
        <Icon name="vrf" />
        <Find q={term("vrf", name)}>{`In VRF ${name}`}</Find>
      </p>
      {vrf !== undefined && (
        <p>
          It imports{" "}
          <Find q={`rt:${vrf.target}`}>
            <span className="addr">{vrf.target}</span>
          </Find>
          , a route target that this route carries.
        </p>
      )}
      {of.rd !== undefined && (
        <p>
          Distinguisher <span className="addr">{of.rd}</span>
        </p>
      )}
      {others > 0 && <p>{plural(others, "other VRF imports", "other VRFs import")} it too.</p>}
      {tags.some((t) => t.kind === "global") && <p>Some routers have it in the global table as well.</p>}
    </div>
  );
}

export function Facts({ of: r, about }: { of: Route; about: string | undefined }) {
  return (
    <section aria-label="Attributes">
      {about !== undefined && <p className="hint">{about}</p>}
      <dl className="facts">
        <One name="Next hop">
          <Find q={`nh:${r.next_hop}`}>{r.next_hop}</Find>
        </One>
        <One name="Local preference">{r.local_pref ?? "None"}</One>
        {r.med !== undefined && <One name="MED">{r.med}</One>}
        <One name="AS path" whole>
          <ASPath route={r} />
        </One>
        <One name="Origin">{r.origin}</One>
        <One name="Changed">
          <Changed at={r.changed_at} />
        </One>
        {r.communities.length + r.large_communities.length > 0 && (
          <One name="Communities" whole>
            <Communities of={r} most={6} />
          </One>
        )}
        {r.route_targets.length > 0 && (
          <One name="Route targets" whole>
            {r.route_targets.map((t) => (
              <Find key={t} q={`rt:${t}`}>{`${t} `}</Find>
            ))}
          </One>
        )}
      </dl>
    </section>
  );
}

const One = ({ name, whole = false, children }: { name: string; whole?: boolean; children: ReactNode }) => (
  <div className={whole ? "fact whole" : "fact"}>
    <dt>{name}</dt>
    <dd className="value">{children}</dd>
  </div>
);
