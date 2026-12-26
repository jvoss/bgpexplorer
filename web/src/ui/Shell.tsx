import { useQuery } from "@tanstack/react-query";
import { Outlet, useLocation, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { LiveProvider } from "../lib/live";
import { MomentsProvider } from "../lib/moments";
import { overviewQuery } from "../lib/queries";
import { asSearch, exact } from "../lib/scope";
import { askToSignIn, useAccess } from "../lib/session";
import { NARROW, useMedia } from "../lib/media";
import { AppearanceMenu } from "./Appearance";
import { Empty, Notice } from "./base";
import { Icon } from "./Icon";
import { LookupButton } from "./LookupForm";
import { opensTo, Rail } from "./Rail";
import { SearchBox } from "./SearchBox";
import { PastStrip, TimeControl } from "./TimeControl";

/** Pages whose content can be moved through time. */
const TIMED = ["/reach", "/search"];

/** The search that finds the route of the page. */
const named = ({ family = "", nlri = "", rd }: { family?: string; nlri?: string; rd?: string }): string =>
  exact({ family, nlri, rd }) ?? nlri;

export function Shell() {
  const s = useSearch({ strict: false });
  const path = useLocation({ select: (l) => l.pathname });
  const [menu, setMenu] = useState(false);
  const access = useAccess();
  const narrow = useMedia(NARROW);
  const overview = useQuery({ ...overviewQuery, enabled: access.full });
  const timed = TIMED.includes(path) && access.history;
  const text =
    path === "/reach"
      ? s.address === undefined
        ? named(s)
        : asSearch(s)
      : path === "/history"
        ? named(s)
        : (s.q ?? "");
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
        <MomentsProvider>
          <div className="beside">
            <header className="top">
              <button
                type="button"
                className="menu"
                aria-label="Menu"
                aria-expanded={menu}
                onClick={() => setMenu(!menu)}
              >
                <Icon name="menu" />
              </button>
              {path !== "/" && (
                <>
                  <SearchBox key={text} initial={text} />
                  <LookupButton />
                </>
              )}
              {timed && <TimeControl at={s.at} />}
              {!narrow && <AppearanceMenu />}
            </header>
            {timed && s.at !== undefined && <PastStrip at={s.at} steps={path === "/reach"} />}
            <div className="page" id="page" data-scroll-restoration-id="page">
              {overview.data?.degraded.includes("routes") === true && (
                <Notice tone="warning">
                  The route database is not answering, so routes cannot be shown right now. Collectors keep recording,
                  and this page recovers by itself.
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
        </MomentsProvider>
      </div>
    </LiveProvider>
  );
}
