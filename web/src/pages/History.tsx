import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useId, useState } from "react";
import { call, client, query } from "../lib/api";
import { familyName, RIBS, routeName } from "../lib/bgp";
import { clock, day, lasting, plural, stamp } from "../lib/format";
import { term } from "../lib/scope";
import { AGAIN, counts, received, tagsOf, type Version, versions } from "../lib/versions";
import { Choice, Empty, Field, Load, Status } from "../ui/base";
import { Differences } from "../ui/Differences";
import { Anatomy } from "../ui/route";
import { TableTag } from "../ui/TableTag";
import { type Span, SPANS } from "../ui/Timeline";

/** Events in one request. Each router has its own, so that many are needed for a few changes. */
const PAGE = 500;

/** What exactly changed on one route, from version to version. */
export function History() {
  const { family, nlri } = useSearch({ from: "/history" });
  if (family === undefined || nlri === undefined)
    return (
      <Empty title="Search for a route first">
        <p>Its page has a link to what changed.</p>
      </Empty>
    );
  return <Changes family={family} nlri={nlri} />;
}

function Changes({ family, nlri }: { family: string; nlri: string }) {
  const { rd, router, field, span: asked } = useSearch({ from: "/history" });
  const navigate = useNavigate({ from: "/history" });
  const span: Span = SPANS.find(([v]) => v === asked)?.[0] ?? "86400000";
  const to = (change: Partial<Record<"router" | "field" | "span", string | undefined>>) =>
    void navigate({ search: (s) => query({ ...s, ...change }), replace: true, resetScroll: false });
  const events = useInfiniteQuery({
    queryKey: ["events", "route", family, nlri, rd, router, span],
    queryFn: ({ pageParam }) =>
      call(
        client.GET("/api/v1/events", {
          params: {
            query: {
              ...query({ nlri, rd, before: pageParam }),
              q: [`family:${family}`, router === undefined ? "" : term("router", router)].filter(Boolean).join(" "),
              from: new Date(Date.now() - Number(span)).toISOString(),
              limit: PAGE,
            },
          },
        }),
      ),
    initialPageParam: "",
    getNextPageParam: (last) => (last.items.length < PAGE ? undefined : last.items.at(-1)?.id),
    placeholderData: keepPreviousData,
  });
  const loaded = events.data?.pages.flatMap((p) => p.items) ?? [];
  const all = versions(loaded);
  const shown = all.filter((v) => (field === undefined ? v.kind !== "again" : tagsOf(v).includes(field)));
  const again = all.filter((v) => v.kind === "again").length;
  const tags = counts(all);
  const route = loaded.find((e) => e.kind === "announce");
  return (
    <>
      <div className="head route-head">
        <h1 className="addr destination">{routeName(nlri)}</h1>
        <TableTag of={route ?? { family, nlri, rd }} large />
        <p>{familyName(family)}</p>
        <div className="actions">
          <Link className="button" to="/reach" search={query({ family, nlri, rd, router })}>
            Open route
          </Link>
        </div>
      </div>
      <div className="results">
        <h2>What changed{router !== undefined && ` on ${router}`}</h2>
        <div className="toolbar history-tools">
          <Choice label="Time span" value={span} options={SPANS} onChange={(v) => to({ span: v })} />
          <RouterField
            key={router}
            value={router}
            known={loaded.map((e) => e.router_name)}
            onChange={(r) => to({ router: r })}
          />
        </div>
        {tags.length > 0 && (
          <div className="toolbar" role="group" aria-label="Only changes of">
            <button type="button" aria-pressed={field === undefined} onClick={() => to({ field: undefined })}>
              All changes
            </button>
            {tags.map(([tag, n]) => (
              <button key={tag} type="button" aria-pressed={field === tag} onClick={() => to({ field: tag })}>
                {tag} <span className="hint">{n}</span>
              </button>
            ))}
          </div>
        )}
        <Load of={events} rows={12}>
          {() => (
            <>
              {shown.length === 0 && (
                <Empty title={field === undefined ? "No change in this time" : "No change of this kind"}>
                  <p>Choose a longer time{field !== undefined && ", or all changes"}.</p>
                </Empty>
              )}
              {shown.length > 0 && (
                <ol className="versions" aria-label="Changes">
                  {shown.map((v, i) => {
                    const before = shown[i - 1];
                    return (
                      <li key={v.id}>
                        {(before === undefined || day(before.time) !== day(v.time)) && <h3>{day(v.time)}</h3>}
                        <Entry of={v} router={router} />
                      </li>
                    );
                  })}
                </ol>
              )}
              {field !== AGAIN && again > 0 && (
                <p>
                  Sent again {again === 1 ? "once" : `${again} times`} without a difference.{" "}
                  <button type="button" className="link" onClick={() => to({ field: AGAIN })}>
                    Show them
                  </button>
                </p>
              )}
              {events.hasNextPage && (
                <button type="button" disabled={events.isFetchingNextPage} onClick={() => void events.fetchNextPage()}>
                  Show older changes
                </button>
              )}
            </>
          )}
        </Load>
      </div>
    </>
  );
}

interface RouterFieldProps {
  value: string | undefined;
  known: string[];
  onChange: (router: string | undefined) => void;
}

function RouterField({ value, known, onChange }: RouterFieldProps) {
  const [text, setText] = useState(value ?? "");
  const list = useId();
  const names = [...new Set(known)].toSorted();
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        onChange(text.trim() || undefined);
      }}
    >
      <Field label="Router">
        {(id) => (
          <input
            id={id}
            type="search"
            list={list}
            placeholder="All routers"
            value={text}
            spellCheck={false}
            autoComplete="off"
            onChange={(e) => {
              setText(e.target.value);
              if (e.target.value === "" || names.includes(e.target.value)) onChange(e.target.value || undefined);
            }}
          />
        )}
      </Field>
      <datalist id={list}>
        {names.map((n) => (
          <option key={n} value={n} />
        ))}
      </datalist>
    </form>
  );
}

const LOOKS = {
  first: { tone: "info", text: "Announced" },
  changed: { tone: "warning", text: "Changed" },
  again: { tone: "neutral", text: "Sent again, nothing differs" },
  withdrawn: { tone: "critical", text: "Withdrawn" },
  back: { tone: "good", text: "Announced again" },
} as const;

function lastedWords(v: Version): string {
  if (v.lasted === undefined) return "";
  const long = lasting(v.lasted);
  if (v.kind === "back") return `after ${long} without a route`;
  return `after ${long}${v.kind === "withdrawn" ? " in place" : " the way it was"}`;
}

/** Which table the change is about. */
function where(v: Version): string {
  const { route: r } = v;
  if (r.source === "bgp") return "What the router advertised";
  if (!received(r)) return RIBS["loc-rib"].help;
  const sender = `AS${r.peer_as}${v.routers.length === 1 ? ` (${r.peer_address})` : ""}`;
  return r.rib.startsWith("adj-in")
    ? `What ${sender} sent${r.rib === "adj-in-post" ? ", after import policy" : ""}`
    : `What was sent to ${sender}${r.rib === "adj-out-pre" ? ", before export policy" : ""}`;
}

/** Up to this many routers are named without asking. */
const FEW = 4;

function Entry({ of: v, router }: { of: Version; router: string | undefined }) {
  const [open, setOpen] = useState(false);
  const { family, nlri, rd } = v.route;
  const [one] = v.routers;
  return (
    <article className={`version ${v.kind}`} aria-label={`${LOOKS[v.kind].text}, ${stamp(v.time)}`}>
      <div className="version-head">
        <time dateTime={v.time} title={stamp(v.time)}>
          {clock(v.time)}
        </time>
        <Status tone={LOOKS[v.kind].tone}>{LOOKS[v.kind].text}</Status>
        <span className="hint">{[where(v), lastedWords(v)].filter(Boolean).join(", ")}</span>
        <Link
          to="/reach"
          search={query({ family, nlri, rd, at: v.time, router: router ?? (v.routers.length === 1 ? one : undefined) })}
        >
          Open at this moment
        </Link>
      </div>
      {router === undefined &&
        (v.routers.length <= FEW ? (
          <p>On {v.routers.join(", ")}</p>
        ) : (
          <details>
            <summary>On {plural(v.routers.length, "router")}</summary>
            <p>{v.routers.toSorted().join(", ")}</p>
          </details>
        ))}
      {v.fields.length > 0 && <Differences of={v.fields} before="Before" after="After" />}
      {!v.known && v.kind !== "withdrawn" && <p className="hint">Before this is not loaded.</p>}
      {v.known && v.kind === "back" && v.fields.length === 0 && (
        <p className="hint">The same as before it went away.</p>
      )}
      {router !== undefined && v.kind !== "withdrawn" && (
        <details onToggle={(e) => setOpen(e.currentTarget.open)}>
          <summary>Every attribute after this change</summary>
          {open && <Anatomy route={v.route} />}
        </details>
      )}
    </article>
  );
}
