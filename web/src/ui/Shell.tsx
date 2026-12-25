import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, without } from "../lib/api";
import { isDestination } from "../lib/bgp";
import { fromInput, stamp, toInput } from "../lib/format";
import { meQuery } from "../lib/session";

const SECTIONS = [
  ["/changes", "Changes"],
  ["/vrfs", "VRFs"],
  ["/route-targets", "Route targets"],
  ["/network", "Network"],
  ["/analytics", "Analytics"],
  ["/anomalies", "Anomalies"],
  ["/alerts", "Alerts"],
] as const;

export function SearchBox({ initial, focus = false }: { initial: string; focus?: boolean }) {
  const [text, setText] = useState(initial);
  const navigate = useNavigate();
  const at = useSearch({ strict: false }).at;
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    const q = text.trim();
    const time = at === undefined ? {} : { at };
    if (q === "") return;
    if (isDestination(q)) void navigate({ to: "/reach", search: { address: q, ...time } });
    else void navigate({ to: "/search", search: { q, ...time } });
  };
  return (
    <form className="search" role="search" onSubmit={submit}>
      <input
        type="search"
        aria-label="Search routes"
        placeholder="Address, prefix, AS65000, MAC, community, rt:65000:100"
        value={text}
        onChange={(e) => setText(e.target.value)}
        // The home page exists to be typed into.
        // eslint-disable-next-line jsx-a11y/no-autofocus
        autoFocus={focus}
        spellCheck={false}
        autoCapitalize="off"
      />
      <button type="submit" className="primary">
        Search
      </button>
    </form>
  );
}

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
  if (at !== undefined && !open) {
    return (
      <div className="time">
        <button type="button" onClick={() => setOpen(true)}>
          Viewing {stamp(at)}
        </button>
        <button type="button" className="primary" onClick={() => go(undefined)}>
          Return to live
        </button>
      </div>
    );
  }
  if (!open) {
    return (
      <div className="time">
        <button type="button" onClick={() => setOpen(true)}>
          Go back in time
        </button>
      </div>
    );
  }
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

function Account() {
  const me = useQuery(meQuery);
  const queries = useQueryClient();
  const signOut = async () => {
    await call(client.POST("/api/v1/auth/logout"));
    queries.clear();
    await queries.resetQueries({ queryKey: ["me"] });
  };
  return (
    <div className="account">
      <Link to="/settings">{me.data?.name ?? "Account"}</Link>
      <button type="button" onClick={() => void signOut()}>
        Sign out
      </button>
    </div>
  );
}

export function Shell() {
  const search = useSearch({ strict: false });
  const timed =
    search.address !== undefined || search.nlri !== undefined || search.q !== undefined || search.at !== undefined;
  const text = search.address ?? search.q ?? search.nlri ?? "";
  return (
    <>
      <a className="skip" href="#main">
        Skip to content
      </a>
      <header className={search.at === undefined ? "top" : "top past"}>
        <div className="masthead">
          <Link to="/" className="brand">
            BGP Explorer
          </Link>
          <SearchBox key={text} initial={text} />
          {timed && search.from === undefined && <TimeControl at={search.at} />}
          <Account />
        </div>
        <nav aria-label="Sections">
          {SECTIONS.map(([to, name]) => (
            <Link key={to} to={to} activeProps={{ "aria-current": "page" }}>
              {name}
            </Link>
          ))}
        </nav>
      </header>
      <main id="main" tabIndex={-1}>
        <Outlet />
      </main>
    </>
  );
}
