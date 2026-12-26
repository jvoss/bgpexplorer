import { Fragment } from "react";
import { term } from "../lib/scope";
import { Icon, type IconName } from "./Icon";
import { Find } from "./route";

/** What a route says about where it lives. Some answers know more than others. */
export interface Tables {
  family: string;
  nlri: string;
  rd?: string | undefined;
  /** Of a peer that is a VRF, as routers report over BMP. */
  peer_rd?: string | undefined;
  peer_rds?: string[];
  /** What those VRFs are called. */
  tables?: string[];
  global?: boolean;
  vrfs?: string[];
  /** Missing when the answer cannot know. */
  vrf_count?: number | undefined;
}

export interface Tag {
  kind: "global" | "vrf" | "reported" | "none" | "l2" | "vpn";
  name: string;
  rd?: string;
  /** How many more VRFs import it, and those with a name. */
  more?: number;
  others?: string[];
  /** Names of VRFs that routers report. */
  tables?: string[];
}

const LAYER2: Record<string, string> = { "l2vpn-evpn": "EVPN", "l2vpn-vpls": "VPLS" };

/** The routing tables a route is in. The list of destinations can hold a prefix of several in one row. */
export function tablesOf(r: Tables): Tag[] {
  const reported = r.peer_rds ?? (r.peer_rd === undefined ? [] : [r.peer_rd]);
  const rd = r.rd ?? reported.join(", ");
  const at = rd === "" ? {} : { rd };
  const unicast = !(r.family.startsWith("vpn") || r.family in LAYER2);
  const global: Tag[] = unicast && (r.global ?? reported.length === 0) ? [{ kind: "global", name: "Global" }] : [];
  const [first, ...others] = r.vrfs ?? [];
  if (first !== undefined) {
    const more = (r.vrf_count ?? 1) - 1;
    return [...global, { kind: "vrf", name: first, ...at, ...(more > 0 && { more, others }) }];
  }
  if (unicast) {
    const tables = r.tables ?? [];
    if (reported.length + tables.length === 0) return global;
    return [...global, { kind: "reported", name: "VRF", ...at, ...(tables.length > 0 && { tables }) }];
  }
  if (r.vrf_count === undefined) return [{ kind: "vpn", name: "VPN", ...at }];
  const layer2 = LAYER2[r.family];
  return layer2 === undefined || r.nlri.startsWith("[5]")
    ? [{ kind: "none", name: "No VRF known", ...at }]
    : [{ kind: "l2", name: layer2, ...at }];
}

const LOOKS: Record<Tag["kind"], { icon: IconName; title: string }> = {
  global: { icon: "globe", title: "The table of the internet, outside every VPN" },
  vrf: { icon: "vrf", title: "This VRF of the catalog imports the route" },
  reported: { icon: "vrf", title: "Routers report it in this VRF, over BMP" },
  none: { icon: "warning", title: "No VRF of the catalog imports its route targets." },
  l2: { icon: "network", title: "It belongs to a bridge domain, not to a VRF" },
  vpn: { icon: "vrf", title: "Inside a VPN. This list does not say in which VRF" },
};

interface TableTagProps {
  of: Tables;
  /** Leads to the routes of the VRF. Not where the page is about it already. */
  link?: boolean;
  large?: boolean;
}

/** Says which routing table a route is in, in shape, sign, words and color. */
export function TableTag({ of, link = true, large = false }: TableTagProps) {
  return (
    <span className={large ? "tables large" : "tables"}>
      {tablesOf(of).map((t) => (
        <span key={t.kind} className="table-of">
          <span className={`tag ${t.kind}`} title={LOOKS[t.kind].title}>
            <Icon name={LOOKS[t.kind].icon} />
            {t.kind === "vrf" ? (
              <>
                VRF <strong>{link ? <Find q={term("vrf", t.name)}>{t.name}</Find> : t.name}</strong>
              </>
            ) : (
              <>
                {t.name}
                {t.tables?.map((name, i) => (
                  <Fragment key={name}>
                    {i > 0 && ","} <strong>{link ? <Find q={term("vrf", name)}>{name}</Find> : name}</strong>
                  </Fragment>
                ))}
              </>
            )}
          </span>
          {t.more !== undefined && <More count={t.more} names={t.others ?? []} />}
          {t.rd !== undefined && <span className="rd">RD {t.rd}</span>}
        </span>
      ))}
    </span>
  );
}

function More({ count, names }: { count: number; names: string[] }) {
  const rest = count - names.length;
  return (
    <span className="hint" title={names.join(", ") + (rest > 0 ? ` and ${rest} more` : "")}>
      +{count} more
    </span>
  );
}
