import { createRootRoute, createRoute, createRouter } from "@tanstack/react-router";
import { Shell } from "./ui/Shell";
import { Administration } from "./pages/admin";
import { Alerts } from "./pages/Alerts";
import { Analytics } from "./pages/Analytics";
import { Anomalies } from "./pages/Anomalies";
import { ASNames } from "./pages/ASNames";
import { Changes } from "./pages/Changes";
import { Communities } from "./pages/Communities";
import { Egress } from "./pages/Egress";
import { History } from "./pages/History";
import { Home } from "./pages/Home";
import { Insights } from "./pages/Insights";
import { MonitorDetail } from "./pages/MonitorDetail";
import { Monitors } from "./pages/Monitors";
import { Network } from "./pages/Network";
import { Collectors } from "./pages/Collectors";
import { Reach } from "./pages/Reach";
import { Reference } from "./pages/Reference";
import { RouterDetail } from "./pages/RouterDetail";
import { Search } from "./pages/Search";
import { Settings } from "./pages/Settings";
import { Targets } from "./pages/Targets";
import { VRFDetail } from "./pages/VRFDetail";
import { VRFs } from "./pages/VRFs";
import { Empty, errorText } from "./ui/base";

type Raw = Record<string, unknown>;

/** Picks text parameters. Numbers appear when a value such as an AS looks like one. */
function texts<K extends string>(raw: Raw, ...keys: K[]): Partial<Record<K, string>> {
  const out: Partial<Record<K, string>> = {};
  for (const k of keys) {
    const v = raw[k];
    if ((typeof v === "string" && v !== "") || typeof v === "number") out[k] = String(v);
  }
  return out;
}

/** Shown when one page fails. The rest of the site goes on working. */
export function Broken({ error, reset }: { error: unknown; reset: () => void }) {
  return (
    <Empty title="This page could not be shown">
      <p>{errorText(error)}</p>
      <button type="button" onClick={reset}>
        Try again
      </button>
    </Empty>
  );
}

const root = createRootRoute({
  component: Shell,
  notFoundComponent: () => (
    <Empty title="This page does not exist">
      <p>Search for a prefix above, or pick a section.</p>
    </Empty>
  ),
});
const at = { getParentRoute: () => root };
const home = createRoute({ ...at, path: "/", component: Home });
const reach = createRoute({
  ...at,
  path: "/reach",
  component: Reach,
  validateSearch: (r: Raw) =>
    texts(r, "address", "vrf", "family", "nlri", "rd", "location", "router", "with", "at", "by", "pick"),
});
const search = createRoute({
  ...at,
  path: "/search",
  component: Search,
  validateSearch: (r: Raw) => texts(r, "q", "by", "at", "pick"),
});
const history = createRoute({
  ...at,
  path: "/history",
  component: History,
  validateSearch: (r: Raw) => texts(r, "family", "nlri", "rd", "router", "field", "span"),
});
const changes = createRoute({
  ...at,
  path: "/changes",
  component: Changes,
  validateSearch: (r: Raw) => texts(r, "q", "from", "to"),
});
const vrfs = createRoute({ ...at, path: "/vrfs", component: VRFs, validateSearch: (r: Raw) => texts(r, "find") });
const vrf = createRoute({
  ...at,
  path: "/vrfs/$id",
  component: VRFDetail,
  validateSearch: (r: Raw) => texts(r, "pick"),
});
const targets = createRoute({ ...at, path: "/route-targets", component: Targets });
const network = createRoute({ ...at, path: "/network", component: Network });
const routerDetail = createRoute({ ...at, path: "/network/$router", component: RouterDetail });
const collectors = createRoute({ ...at, path: "/collectors", component: Collectors });
const egress = createRoute({ ...at, path: "/egress", component: Egress });
const asNames = createRoute({ ...at, path: "/as-names", component: ASNames });
const communities = createRoute({ ...at, path: "/communities", component: Communities });
const insights = createRoute({
  ...at,
  path: "/insights/$part",
  component: Insights,
  validateSearch: (r: Raw) => texts(r, "router", "asn"),
});
const analytics = createRoute({ ...at, path: "/analytics", component: Analytics });
const anomalies = createRoute({
  ...at,
  path: "/anomalies",
  component: Anomalies,
  validateSearch: (r: Raw) => texts(r, "severity"),
});
const monitors = createRoute({ ...at, path: "/monitors", component: Monitors });
const monitor = createRoute({ ...at, path: "/monitors/$id", component: MonitorDetail });
const admin = createRoute({
  ...at,
  path: "/admin/$part",
  component: Administration,
  validateSearch: (r: Raw) => texts(r, "q", "group", "access", "kind", "state", "who", "action"),
});
const alerts = createRoute({ ...at, path: "/alerts", component: Alerts });
const settings = createRoute({ ...at, path: "/settings", component: Settings });
const reference = createRoute({ ...at, path: "/reference", component: Reference });

export const routeTree = root.addChildren([
  home,
  reach,
  search,
  history,
  changes,
  vrfs,
  vrf,
  targets,
  network,
  routerDetail,
  collectors,
  egress,
  asNames,
  communities,
  insights,
  analytics,
  anomalies,
  monitors,
  monitor,
  admin,
  alerts,
  settings,
  reference,
]);

// Values stay plain text in the URL, so that links can be written by hand.
export const parseSearch = (s: string): Raw => Object.fromEntries(new URLSearchParams(s));
export const stringifySearch = (o: Raw): string => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (typeof v === "string") p.set(k, v);
  const s = p.toString();
  return s === "" ? "" : `?${s}`;
};

export const makeRouter = () =>
  createRouter({
    routeTree,
    parseSearch,
    stringifySearch,
    scrollRestoration: true,
    scrollToTopSelectors: ["#page"],
    defaultPreload: false,
    defaultErrorComponent: Broken,
  });

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof makeRouter>;
  }
}
