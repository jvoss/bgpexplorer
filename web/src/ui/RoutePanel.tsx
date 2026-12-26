import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { call, client, type Fleet, type Found, type ListedRoute, query, type Route } from "../lib/api";
import { routeName } from "../lib/bgp";
import { plural } from "../lib/format";
import { timed } from "../lib/live";
import { term } from "../lib/scope";
import { useSettled } from "../lib/settled";
import { ticket } from "../lib/ticket";
import { Copy, Load, Status } from "./base";
import { Icon } from "./Icon";
import { ASPath, Changed, Find } from "./route";
import { type Tables, tablesOf, TableTag } from "./TableTag";

interface RoutePanelProps {
  row: ListedRoute | Found;
  at: string | undefined;
  onClose: () => void;
}

/** The chosen row of a list in short, beside the list. */
export function RoutePanel({ row, at, onClose }: RoutePanelProps) {
  const target = query({ family: row.family, nlri: row.nlri, rd: row.rd });
  // The arrow keys can run through many rows.
  const asked = useSettled(`${row.family} ${row.rd ?? ""} ${row.nlri}`, 150);
  const settled = asked === `${row.family} ${row.rd ?? ""} ${row.nlri}`;
  const fleet = useQuery({
    queryKey: ["reach", target, undefined, at],
    queryFn: () => call(client.GET("/api/v1/routes/routers", { params: { query: query({ ...target, at }) } })),
    enabled: settled,
    ...timed(at),
  });
  const single = "as_path" in row ? row : undefined;
  const most = fleet.data?.paths[0];
  return (
    <aside className="side" aria-label="Chosen route">
      <div className="side-in">
        <div className="side-head">
          <h2 className="addr">{routeName(row.nlri)}</h2>
          <button type="button" className="square" aria-label="Close" onClick={onClose}>
            <Icon name="close" />
          </button>
        </div>
        <Membership of={row} fleet={fleet.data} />
        <Load of={fleet}>
          {({ answer }) => (
            <div className="answer">
              <p>{answer.headline}</p>
              <ul>
                {answer.points.map((p) => (
                  <li key={p.text}>
                    <Status tone={p.tone}>{p.text}</Status>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </Load>
        {single !== undefined ? (
          <Facts of={single} about={`As ${single.router_name} has it`} />
        ) : (
          most !== undefined && (
            <Facts
              of={most.route}
              about={
                (fleet.data?.paths.length ?? 1) > 1
                  ? `The path most routers use, ${most.routers} of ${fleet.data?.routers.length ?? 0}`
                  : undefined
              }
            />
          )
        )}
        <div className="actions start">
          <Link className="button primary" to="/reach" search={query({ ...target, at })}>
            Open route
          </Link>
          {fleet.data !== undefined && (
            <Copy text={() => ticket(fleet.data.answer, target, at)}>Copy for a ticket</Copy>
          )}
        </div>
      </div>
    </aside>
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

function Facts({ of: r, about }: { of: Route; about: string | undefined }) {
  return (
    <section aria-label="Attributes">
      {about !== undefined && <p className="hint">{about}</p>}
      <dl className="facts">
        <One name="Next hop">
          <Find q={`nh:${r.next_hop}`}>{r.next_hop}</Find>
        </One>
        <One name="Local preference">{r.local_pref ?? "None"}</One>
        <One name="AS path" whole>
          <ASPath route={r} />
        </One>
        <One name="Origin">{r.origin}</One>
        <One name="Changed">
          <Changed at={r.changed_at} />
        </One>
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
