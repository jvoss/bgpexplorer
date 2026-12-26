import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useLocation, useNavigate } from "@tanstack/react-router";
import { call, client, type Me } from "../lib/api";
import { plural, short } from "../lib/format";
import { NARROW, useMedia } from "../lib/media";
import { overviewQuery } from "../lib/queries";
import { type Access, askToSignIn, meQuery, useAccess, useCan } from "../lib/session";
import { AppearanceMenu } from "./Appearance";
import { Icon, type IconName } from "./Icon";
import { Logo } from "./Logo";
import { Menu } from "./Menu";
import { Pulse } from "./Pulse";

const GROUPS: [heading: string, pages: [to: string, name: string, icon: IconName][]][] = [
  [
    "Routes",
    [
      ["/", "Search", "search"],
      ["/changes", "Changes", "changes"],
    ],
  ],
  [
    "Catalog",
    [
      ["/vrfs", "VRFs", "vrf"],
      ["/route-targets", "Route targets", "target"],
      ["/as-names", "AS names", "tag"],
      ["/communities", "Communities", "label"],
    ],
  ],
  [
    "Network",
    [
      ["/network", "Routers", "network"],
      ["/collectors", "Collectors", "plug"],
      ["/egress", "Egress", "egress"],
    ],
  ],
  [
    "Watch",
    [
      ["/anomalies", "Anomalies", "warning"],
      ["/monitors", "Monitors", "gauge"],
      ["/alerts", "Alerts", "bell"],
    ],
  ],
  [
    "Analyze",
    [
      ["/analytics", "Analytics", "chart"],
      ["/insights/prefixes", "Insights", "bulb"],
    ],
  ],
  [
    "System",
    [
      ["/reference", "API reference", "code"],
      ["/admin/people", "Administration", "shield"],
    ],
  ],
];

const ROLES: Record<Me["role"], string> = {
  guest: "Guest",
  limited: "Limited",
  viewer: "Viewer",
  operator: "Operator",
  admin: "Administrator",
};

/** Whether a page has something to show to people with limited access. */
export const opensTo = (path: string, a: Access): boolean =>
  a.full ||
  path === "/" ||
  path === "/reach" ||
  path === "/reference" ||
  (path === "/search" && a.search) ||
  (path === "/settings" && !a.guest);

/** Which entry of the menu a page belongs to. */
function entry(path: string): string {
  if (["/search", "/reach", "/history"].includes(path)) return "/";
  const [, first = ""] = path.split("/");
  return { admin: "/admin/people", insights: "/insights/prefixes" }[first] ?? `/${first}`;
}

function Account({ onLeave }: { onLeave: () => void }) {
  const me = useQuery(meQuery).data;
  const queries = useQueryClient();
  const navigate = useNavigate();
  const signOut = async () => {
    await call(client.POST("/api/v1/auth/logout"));
    // First who this is, which takes the page away. Then nothing of it is left.
    await queries.resetQueries({ queryKey: ["me"] });
    queries.removeQueries({ predicate: (q) => q.queryKey[0] !== "me" && q.queryKey[0] !== "theme" });
  };
  if (me === undefined || me.role === "guest")
    return (
      <button type="button" className="account" onClick={() => askToSignIn()}>
        <Icon name="person" />
        <strong>Sign in</strong>
      </button>
    );
  const role = ROLES[me.role];
  return (
    <Menu
      label={`${me.name}, ${role}`}
      title="Account"
      className="account"
      place="above"
      face={
        <>
          <Icon name="person" />
          <span>
            {me.name}
            <span className="hint">{role}</span>
          </span>
          <Icon name="down" />
        </>
      }
      items={[
        {
          name: me.via === "session" ? "Password and API keys" : "Account and API keys",
          icon: "person",
          act: () => {
            onLeave();
            void navigate({ to: "/settings" });
          },
        },
        ...(me.via === "session" || me.via === "sso"
          ? [{ name: "Sign out", icon: "leave" as const, act: () => void signOut() }]
          : []),
      ]}
    />
  );
}

export function Rail({ onLeave }: { onLeave: () => void }) {
  const access = useAccess();
  const admin = useCan("admin");
  const here = entry(useLocation({ select: (l) => l.pathname }));
  const narrow = useMedia(NARROW);
  const overview = useQuery({ ...overviewQuery, enabled: access.full });
  const anomalies = (overview.data?.open_anomalies ?? []).reduce((n, a) => n + a.count, 0);
  const down = overview.data?.peers_down ?? 0;
  const badges: Record<string, [number, string]> = {
    "/anomalies": [anomalies, plural(anomalies, "open anomaly", "open anomalies")],
    "/network": [down, `${plural(down, "session")} down`],
  };
  const open = (to: string) => (to.startsWith("/admin/") ? admin : opensTo(to, access));
  return (
    <div className="rail">
      <div className="rail-head">
        <Link to="/" className="brand" onClick={onLeave}>
          <Logo />
          BGP Explorer
        </Link>
        {narrow && <AppearanceMenu />}
      </div>
      <nav aria-label="Sections">
        {GROUPS.map(([heading, pages]) => [heading, pages.filter(([to]) => open(to))] as const)
          .filter(([, pages]) => pages.length > 0)
          .map(([heading, pages]) => (
            <section key={heading}>
              <h2>{heading}</h2>
              <ul>
                {pages.map(([to, name, icon]) => {
                  const [n, what] = badges[to] ?? [0, ""];
                  return (
                    <li key={to}>
                      <Link to={to} aria-current={to === here ? "page" : undefined} onClick={onLeave}>
                        <Icon name={icon} />
                        {name}
                        {n > 0 && (
                          <span className="badge">
                            <span aria-hidden="true">{short(n)}</span>
                            <span className="sr">, {what}</span>
                          </span>
                        )}
                      </Link>
                    </li>
                  );
                })}
              </ul>
            </section>
          ))}
      </nav>
      <div className="rail-foot">
        <Pulse onLeave={onLeave} />
        <Account onLeave={onLeave} />
      </div>
    </div>
  );
}
