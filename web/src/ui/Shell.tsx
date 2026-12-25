import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useLocation, useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, without } from "../lib/api";
import { fromInput, plural, short, stamp, toInput } from "../lib/format";
import { LiveProvider, useLive } from "../lib/live";
import { overviewQuery } from "../lib/queries";
import { asSearch } from "../lib/scope";
import { type Access, askToSignIn, meQuery, useAccess, useCan } from "../lib/session";
import { Empty, Notice, Status } from "./base";
import { Icon, type IconName } from "./Icon";
import { Mascot } from "./Mascot";
import { SearchBox } from "./SearchBox";

const SECTIONS: [to: string, name: string, icon: IconName][][] = [
  [
    ["/", "Search", "search"],
    ["/changes", "Changes", "changes"],
    ["/vrfs", "VRFs", "vrf"],
    ["/route-targets", "Route targets", "target"],
    ["/as-names", "AS names", "tag"],
    ["/communities", "Communities", "label"],
  ],
  [
    ["/network", "Network", "network"],
    ["/collectors", "Collectors", "plug"],
    ["/egress", "Egress", "egress"],
    ["/analytics", "Analytics", "chart"],
    ["/insights/prefixes", "Insights", "bulb"],
    ["/anomalies", "Anomalies", "warning"],
    ["/monitors", "Monitors", "gauge"],
    ["/alerts", "Alerts", "bell"],
  ],
  [["/reference", "API reference", "code"]],
];

/** Whether a page has something to show to people with limited access. */
const opensTo = (path: string, a: Access): boolean =>
  a.full || path === "/" || path === "/reach" || (path === "/search" && a.search) || (path === "/settings" && !a.guest);

function TimeControl({ at }: { at: string | undefined }) {
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [hourAgo] = useState(() => Date.now() - 3_600_000);
  const go = (t: string | undefined) => {
    setOpen(false);
    void navigate({ to: ".", search: (s) => (t === undefined ? without(s, "at") : { ...s, at: t }) });
  };
  const submit = (e: SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    const v = new FormData(e.currentTarget).get("time");
    if (typeof v === "string") go(fromInput(v));
  };
  if (open) {
    return (
      <form className="time" onSubmit={submit}>
        <label>
          UTC time
          <input type="datetime-local" name="time" step="1" required defaultValue={toInput(at ?? hourAgo)} />
        </label>
        <button type="submit" className="primary">
          Go
        </button>
        <button type="button" onClick={() => setOpen(false)}>
          Cancel
        </button>
      </form>
    );
  }
  return (
    <div className="time">
      <button type="button" onClick={() => setOpen(true)}>
        <Icon name="clock" />
        {at === undefined ? "Go back in time" : `Viewing ${stamp(at)}`}
      </button>
      {at !== undefined && (
        <button type="button" className="primary" onClick={() => go(undefined)}>
          Return to live
        </button>
      )}
    </div>
  );
}

function Pulse() {
  const { state, rate } = useLive();
  if (state !== "live") {
    return (
      <div className="pulse">
        <Status tone="warning">{state === "late" ? "Reconnecting" : "Paused"}</Status>
        <p className="hint">{state === "late" ? "This page may be out of date" : "Resumes when you come back"}</p>
      </div>
    );
  }
  return (
    <div className="pulse">
      <Status tone="good">Live</Status>
      <p className="hint">{rate === 0 ? "No route is changing" : `${short(Math.ceil(rate))} route changes a second`}</p>
    </div>
  );
}

function Rail({ onLeave }: { onLeave: () => void }) {
  const me = useQuery(meQuery);
  const access = useAccess();
  const path = useLocation({ select: (l) => l.pathname });
  const overview = useQuery({ ...overviewQuery, enabled: access.full });
  const queries = useQueryClient();
  const anomalies = (overview.data?.open_anomalies ?? []).reduce((n, a) => n + a.count, 0);
  const badges: Record<string, [number, string]> = {
    "/anomalies": [anomalies, plural(anomalies, "open anomaly", "open anomalies")],
    "/network": [overview.data?.peers_down ?? 0, `${plural(overview.data?.peers_down ?? 0, "session")} down`],
  };
  const admin = useCan("admin");
  const signOut = async () => {
    await call(client.POST("/api/v1/auth/logout"));
    // First who this is, which takes the page away. Then nothing of it is left.
    await queries.resetQueries({ queryKey: ["me"] });
    queries.removeQueries({ predicate: (q) => q.queryKey[0] !== "me" });
  };
  return (
    <div className="rail">
      <Link to="/" className="brand" onClick={onLeave}>
        <Mascot size={36} />
        BGP Explorer
      </Link>
      <nav aria-label="Sections">
        {SECTIONS.map((group) => (
          <ul key={group[0]?.[0]}>
            {group
              .filter(([to]) => opensTo(to, access))
              .map(([to, name, icon]) => {
                const [n, what] = badges[to] ?? [0, ""];
                return (
                  <li key={to}>
                    <Link
                      to={to}
                      activeOptions={{ exact: to === "/" }}
                      activeProps={{ "aria-current": "page" }}
                      onClick={onLeave}
                    >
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
        ))}
        {admin && (
          <ul>
            <li>
              <Link
                to="/admin/$part"
                params={{ part: "people" }}
                aria-current={path.startsWith("/admin/") ? "page" : undefined}
                onClick={onLeave}
              >
                <Icon name="shield" />
                Administration
              </Link>
            </li>
          </ul>
        )}
      </nav>
      <div className="rail-foot">
        <Pulse />
        <div className="account">
          {access.guest ? (
            <button type="button" className="link" onClick={() => askToSignIn()}>
              <Icon name="person" />
              Sign in
            </button>
          ) : (
            <Link to="/settings" activeProps={{ "aria-current": "page" }} onClick={onLeave}>
              <Icon name="person" />
              {me.data?.name ?? "Account"}
            </Link>
          )}
          {(me.data?.via === "session" || me.data?.via === "sso") && (
            <button type="button" aria-label="Sign out" title="Sign out" onClick={() => void signOut()}>
              <Icon name="leave" />
            </button>
          )}
        </div>
      </div>
    </div>
  );
}

/** Pages whose content can be moved through time. */
const TIMED = ["/reach", "/search"];

export function Shell() {
  const s = useSearch({ strict: false });
  const path = useLocation({ select: (l) => l.pathname });
  const [menu, setMenu] = useState(false);
  const access = useAccess();
  const overview = useQuery({ ...overviewQuery, enabled: access.full });
  const text = path === "/reach" ? (s.address === undefined ? (s.nlri ?? "") : asSearch(s)) : (s.q ?? "");
  return (
    <LiveProvider watch={s.address ?? s.nlri ?? ""}>
      <a className="skip" href="#main">
        Skip to content
      </a>
      <div className={menu ? "app menu-open" : "app"}>
        <Rail onLeave={() => setMenu(false)} />
        <button
          type="button"
          className="shade"
          aria-label="Close menu"
          tabIndex={menu ? 0 : -1}
          onClick={() => setMenu(false)}
        />
        <div className="page" id="page" data-scroll-restoration-id="page">
          <header className={s.at === undefined ? "top" : "top past"}>
            <button
              type="button"
              className="menu"
              aria-label="Menu"
              aria-expanded={menu}
              onClick={() => setMenu(!menu)}
            >
              <Icon name="menu" />
            </button>
            {path !== "/" && <SearchBox key={text} initial={text} />}
            {TIMED.includes(path) && access.history && <TimeControl at={s.at} />}
          </header>
          {overview.data?.degraded.includes("routes") === true && (
            <Notice tone="warning">
              The route database is not answering, so routes cannot be shown right now. Collectors keep recording, and
              this page recovers by itself.
            </Notice>
          )}
          <main id="main" tabIndex={-1}>
            {opensTo(path, access) ? (
              <Outlet />
            ) : (
              <Empty title="Your access does not include this page">
                {access.guest ? (
                  <button type="button" onClick={() => askToSignIn()}>
                    Sign in to see more
                  </button>
                ) : (
                  <p>Ask an administrator to open it for you.</p>
                )}
              </Empty>
            )}
          </main>
        </div>
      </div>
    </LiveProvider>
  );
}
