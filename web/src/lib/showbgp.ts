import type { Route, View } from "./api";
import { routeName } from "./bgp";

/** A router's choice the way routers print it, to paste where people expect that. */
export function showBGP(v: View, at: string | undefined): string {
  const then = new Date(at ?? Date.now()).toISOString().slice(0, 19).replace("T", " ");
  const [first] = v.selected;
  const about = first === undefined ? v.prefix : routeName(first.nlri);
  const head = [
    `BGP routing table entry for ${about === undefined || about === "" ? "this destination" : about}${first?.rd === undefined ? "" : `, RD ${first.rd}`}`,
    `Router ${v.router}${v.addresses[0] === undefined ? "" : ` (${v.addresses[0]})`}${v.location === undefined || v.location === "" ? "" : `, ${v.location}`}`,
    `As of ${then} UTC`,
    "",
  ];
  if (first === undefined) return [...head, "  No route"].join("\n");
  const known = v.candidates.length > 0 ? v.candidates : v.selected.map((route) => ({ route, selected: true }));
  // What was learned from inside may be missing among what neighbors sent.
  const used = known.some((c) => c.selected) ? [] : v.selected.map((route) => ({ route, selected: true }));
  return [...head, ...[...used, ...known].flatMap((c) => entry(c.route, c.selected))].join("\n");
}

function entry(r: Route, best: boolean): string[] {
  const facts = [
    `Origin ${r.origin.toUpperCase()}`,
    r.med !== undefined && `metric ${r.med}`,
    r.local_pref !== undefined && `localpref ${r.local_pref}`,
    best && "best",
  ].filter((x) => x !== false);
  const list = (name: string, of: string[]) => (of.length === 0 ? [] : [`      ${name}: ${of.join(" ")}`]);
  return [
    `  ${r.as_path || "Local"}`,
    `    ${r.next_hop} from ${r.peer_address} (AS${r.peer_as})`,
    `      ${facts.join(", ")}`,
    ...list("Community", r.communities),
    ...list("Large community", r.large_communities),
    ...list("Extended community", r.ext_communities),
    ...(r.originator_id === undefined
      ? []
      : [`      Originator: ${r.originator_id}, cluster list: ${r.cluster_list.join(" ")}`]),
    ...list("Label", r.labels.map(String)),
    `      Last update: ${r.changed_at.slice(0, 19).replace("T", " ")} UTC`,
  ];
}
