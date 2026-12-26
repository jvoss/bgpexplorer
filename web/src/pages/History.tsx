import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useId, useState } from "react";
import { call, client, query } from "../lib/api";
import { familyName, RIBS, routeName } from "../lib/bgp";
import { clock, count, day, lasting, plural, stamp } from "../lib/format";
import { AGAIN, counts, read, received, tagsOf, type Version } from "../lib/versions";
import { Choice, Empty, Field, Load, Status } from "../ui/base";
import { Differences } from "../ui/Differences";
import { Anatomy } from "../ui/route";
import { useNames } from "../ui/Suggest";
import { TableTag } from "../ui/TableTag";
import { type Span, SPANS } from "../ui/Timeline";

const PAGE = 50;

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
  const again = field === AGAIN;
  const events = useInfiniteQuery({
    queryKey: ["versions", family, nlri, rd, router, span, again],
    queryFn: ({ pageParam }) =>
      call(
        client.GET("/api/v1/routes/versions", {
          params: {
            query: {
              ...query({ rd, router, before: pageParam }),
              ...(again && { again }),
              family,
              nlri,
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
  const all = (events.data?.pages.flatMap((p) => p.items) ?? []).map(read);
  const shown = all.filter((v) => field === undefined || tagsOf(v).includes(field));
  const tags = counts(all);
  // A count of a part would pass for a count of all.
  const whole = !events.hasNextPage;
  const route = all.find((v) => v.kind !== "withdrawn")?.route;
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
          <RouterField key={router} value={router} onChange={(r) => to({ router: r })} />
        </div>
        {(tags.length > 0 || field !== undefined) && (
          <div className="toolbar" role="group" aria-label="Only changes of">
            <button type="button" aria-pressed={field === undefined} onClick={() => to({ field: undefined })}>
              All changes
            </button>
            {tags.map(([tag, n]) => (
              <button key={tag} type="button" aria-pressed={field === tag} onClick={() => to({ field: tag })}>
                {tag} {whole && <span className="hint">{n}</span>}
              </button>
            ))}
            <button type="button" aria-pressed={again} onClick={() => to({ field: AGAIN })}>
              {AGAIN}
            </button>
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
  onChange: (router: string | undefined) => void;
}

function RouterField({ value, onChange }: RouterFieldProps) {
  const [text, setText] = useState(value ?? "");
  const list = useId();
  const names = useNames("router", text);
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
  if (v.lasted_seconds === undefined) return "";
  const long = (v.lasted_longer === true ? "more than " : "") + lasting(v.lasted_seconds * 1000);
  if (v.kind === "back") return `after ${long} without a route`;
  return `after ${long}${v.kind === "withdrawn" ? " in place" : " the way it was"}`;
}

/** Which table the change is about. */
function where(v: Version): string {
  const { route: r } = v;
  if (r.source === "bgp") return "What the router advertised";
  if (!received(r)) return RIBS["loc-rib"].help;
  const sender = `AS${r.peer_as}${v.routers === 1 ? ` (${r.peer_address})` : ""}`;
  return r.rib.startsWith("adj-in")
    ? `What ${sender} sent${r.rib === "adj-in-post" ? ", after import policy" : ""}`
    : `What was sent to ${sender}${r.rib === "adj-out-pre" ? ", before export policy" : ""}`;
}

/** Up to this many routers are named without asking. */
const FEW = 4;

function Entry({ of: v, router }: { of: Version; router: string | undefined }) {
  const [open, setOpen] = useState(false);
  const { family, nlri, rd } = v.route;
  const [one] = v.router_names;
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
          search={query({ family, nlri, rd, at: v.time, router: router ?? (v.routers === 1 ? one : undefined) })}
        >
          Open at this moment
        </Link>
      </div>
      {router === undefined &&
        (v.routers <= FEW ? (
          <p>
            On {v.router_names.join(", ")}
            {v.changes > v.routers && `, ${count(v.changes)} times`}
          </p>
        ) : (
          <details>
            <summary>On {plural(v.routers, "router")}</summary>
            <p>
              {v.router_names.join(", ")}
              {v.routers > v.router_names.length && ` and ${count(v.routers - v.router_names.length)} more`}
            </p>
          </details>
        ))}
      {v.fields.length > 0 && <Differences of={v.fields} before="Before" after="After" />}
      {v.kind === "first" && <p className="hint">Nothing is known of before.</p>}
      {v.kind === "changed" && v.fields.length === 0 && (
        <p className="hint">Only the order of its attributes differs, or one that is not shown here.</p>
      )}
      {v.before !== undefined && v.kind === "back" && v.fields.length === 0 && (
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
