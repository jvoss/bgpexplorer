import { Link, useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { type Fleet, query } from "../../lib/api";
import { familyName, routeName } from "../../lib/bgp";
import { exact, term } from "../../lib/scope";
import { useAccess } from "../../lib/session";
import { ticket } from "../../lib/ticket";
import { Copy } from "../../ui/base";
import type { Destination } from "../../ui/Inspector";
import { Pick as PickOne } from "../../ui/Pick";
import { Find } from "../../ui/route";
import { useNames } from "../../ui/Suggest";
import { type Tables, tablesOf, TableTag } from "../../ui/TableTag";

interface HeadProps {
  target: Destination;
  /** The answer, once it belongs to this question. */
  of: Fleet | undefined;
  location: string | undefined;
  router: string | undefined;
  at: string | undefined;
}

/** What the answer says about the routing tables, in the words of a label. */
function tables({ family, nlri, rd, vrf }: Destination, of: Fleet | undefined): Tables {
  if (of?.table !== undefined) {
    const rds = of.paths.flatMap((p) => p.route.peer_rd ?? []);
    return { family: "ipv4-unicast", nlri: "", global: false, peer_rds: [...new Set(rds)], tables: [of.table] };
  }
  if (vrf !== undefined) return { family: "vpnv4", nlri: "", vrfs: [vrf], vrf_count: 1 };
  const peers = (of?.paths ?? []).map((p) => p.route.peer_rd);
  return {
    family: family ?? "ipv4-unicast",
    nlri: nlri ?? "",
    rd,
    vrfs: (of?.vrfs ?? []).map((v) => v.name),
    // Without a path its route targets are not known, so nothing follows from finding no VRF.
    vrf_count: of === undefined || peers.length === 0 ? undefined : of.vrf_count,
    ...(family !== undefined &&
      peers.length > 0 && {
        global: peers.includes(undefined),
        peer_rds: [...new Set(peers.filter((p) => p !== undefined))],
      }),
  };
}

/** The question of a looking glass: how does it look from there? */
function SeenFrom({ of, location, router }: Pick<HeadProps, "location" | "router"> & { of: Fleet | undefined }) {
  const navigate = useNavigate({ from: "/reach" });
  const { full } = useAccess();
  const [text, setText] = useState("");
  const wanted = text.trim().toLowerCase();
  const routers = of?.routers ?? [];
  const known = useNames("location", text);
  const places = full
    ? known
    : [...new Set(routers.map((r) => r.location))].filter((l) => l !== "" && l.toLowerCase().includes(wanted));
  const options = [
    ...places.map((name) => ({ name, hint: "Location" })),
    ...routers
      .filter((r) => r.router.toLowerCase().includes(wanted) && !places.includes(r.router))
      .map((r) => ({ name: r.router, hint: r.location || "Router" })),
  ];
  // Before anybody types, a few of both kinds show what fits here.
  const first =
    wanted === "" ? [...options.slice(0, Math.min(4, places.length)), ...options.slice(places.length)] : options;
  return (
    <PickOne
      label="Seen from"
      placeholder="All routers"
      value={router ?? location}
      options={first}
      text={text}
      onText={setText}
      onPick={(name) =>
        void navigate({
          search: (s) => {
            const rest = { ...s, pick: undefined, with: undefined, router: undefined };
            if (name === undefined) return query({ ...rest, location: undefined });
            return query(places.includes(name) ? { ...rest, location: name } : { ...rest, router: name });
          },
          resetScroll: false,
        })
      }
    />
  );
}

export function Head({ target, of, location, router, at }: HeadProps) {
  const { full } = useAccess();
  const { address, nlri, family } = target;
  const route = of?.paths[0]?.route;
  const one =
    family !== undefined && nlri !== undefined
      ? { family, nlri, rd: target.rd }
      : route && { family: route.family, nlri: route.nlri, rd: route.rd };
  const q = one === undefined ? undefined : exact(one);
  const about = [family === undefined ? "" : familyName(family), location === undefined ? "" : `from ${location}`];
  return (
    <div className="head route-head">
      <h1 className="addr destination">{address ?? routeName(nlri ?? "")}</h1>
      <TableTag of={tables(target, of)} large />
      <p>{about.filter(Boolean).join(", ")}</p>
      <div className="actions">
        <SeenFrom of={of} location={location} router={router} />
        {of !== undefined && <Copy text={() => ticket(of.answer, { ...target, router }, at)}>Copy for a ticket</Copy>}
        {full && one !== undefined && (
          <Link className="button" to="/history" search={query({ ...one, router })}>
            What changed
          </Link>
        )}
        {full && q !== undefined && (
          <Link className="button" to="/changes" search={{ q }}>
            Watch changes
          </Link>
        )}
      </div>
    </div>
  );
}

/** Which routing table the route is in, and what put it there. The global table needs no more than its label. */
export function Membership({ target, of, at }: Pick<HeadProps, "target" | "at"> & { of: Fleet }) {
  const in_ = tables(target, of);
  const [tag] = tablesOf(in_).filter((t) => t.kind !== "global");
  if (tag === undefined || tag.kind === "vpn") return null;
  const main = target.vrf === undefined ? of.vrfs[0] : of.vrfs.find((v) => v.name === target.vrf);
  const others = of.vrfs.filter((v) => v !== main);
  const rest = of.vrf_count - of.vrfs.length;
  const rds =
    target.rd !== undefined ? [target.rd] : [...new Set(of.paths.flatMap((p) => p.route.rd ?? p.route.peer_rd ?? []))];
  return (
    <section className={tag.kind === "vrf" ? "membership vrf" : "membership"} aria-label="Routing table">
      <div>
        <p className="hint">Routing table</p>
        <p className="member-name">
          {tag.kind === "vrf" ? (
            <span>
              VRF <Find q={term("vrf", tag.name)}>{tag.name}</Find>
            </span>
          ) : of.table !== undefined ? (
            <span>
              VRF <Find q={term("vrf", of.table)}>{of.table}</Find>
            </span>
          ) : (
            tag.name
          )}
        </p>
        {main?.customer !== undefined && main.customer !== "" && <p>Customer {main.customer}</p>}
        {tag.kind === "none" && <p>No VRF of the catalog imports its route targets.</p>}
        {tag.kind === "reported" && <p>Your routers report this VRF over BMP.</p>}
        {of.table !== undefined && target.vrf === undefined && <p>The global table has no route to this address.</p>}
        {at !== undefined && main !== undefined && <p className="hint">By the VRFs of today.</p>}
      </div>
      {main !== undefined && (
        <div>
          <p className="hint">Because it imports</p>
          <p className="addr">
            <Find q={`rt:${main.target}`}>{main.target}</Find>
          </p>
        </div>
      )}
      {rds.length > 0 && (
        <div>
          <p className="hint">{rds.length === 1 ? "Distinguisher" : "Distinguishers"}</p>
          {rds.slice(0, 3).map((rd) => (
            <p key={rd} className="addr">
              <Find q={`rd:${rd}`}>{rd}</Find>
            </p>
          ))}
          {rds.length > 3 && <p className="hint">and {rds.length - 3} more</p>}
        </div>
      )}
      {others.length > 0 && (
        <div>
          <p className="hint">Also imported by</p>
          {others.map((v) => (
            <p key={v.id}>
              <Find q={term("vrf", v.name)}>{v.name}</Find>
            </p>
          ))}
          {rest > 0 && <p className="hint">and {rest} more</p>}
        </div>
      )}
    </section>
  );
}
