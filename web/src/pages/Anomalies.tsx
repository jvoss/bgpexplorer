import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { type Anomaly, type AnomalyScope, call, client, type KindInfo, query } from "../lib/api";
import { KIND_GROUPS, KINDS, kindName, NEEDS, type Tone } from "../lib/bgp";
import { ago, plural, stamp } from "../lib/format";
import { kindsQuery, scopeQuery } from "../lib/queries";
import { useServerPages } from "../lib/rows";
import { useCan } from "../lib/session";
import { Choice, Empty, errorText, Field, Finder, Load, Notice, Pager, SelectField, Status } from "../ui/base";
import { RouteLink } from "../ui/route";

export const tone = (severity: string): Tone =>
  severity === "critical" ? "critical" : severity === "warning" ? "warning" : "info";

export const SEVERITY: Record<Anomaly["severity"], string> = {
  critical: "Critical",
  warning: "Warning",
  info: "Notice",
};
const isSeverity = (v: string): v is Anomaly["severity"] => v in SEVERITY;
const label = (k: string): string => (k[0]?.toUpperCase() ?? "") + k.slice(1).replaceAll("_", " ");

const show = (v: unknown): string => {
  if (Array.isArray(v)) return v.map(show).join(", ");
  if (typeof v === "object" && v !== null)
    return Object.entries(v)
      .map(([k, x]) => `${k.replaceAll("_", " ")} ${show(x)}`)
      .join(", ");
  return String(v);
};

function Item({ of: a }: { of: Anomaly }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const update = useMutation({
    mutationFn: (status: Anomaly["status"]) =>
      call(client.PATCH("/api/v1/anomalies/{id}", { params: { path: { id: a.id } }, body: { status } })),
    onSuccess: () => queries.invalidateQueries({ queryKey: ["anomalies"] }),
  });
  return (
    <li className="anomaly">
      <div>
        <Status tone={tone(a.severity)}>{SEVERITY[a.severity]}</Status>
        <h2>{a.title}</h2>
        <p>
          {kindName(a.kind)}. {KINDS[a.kind]?.help}.
        </p>
        {a.nlri !== undefined && a.family !== undefined && (
          <p>
            <RouteLink
              route={{ family: a.family, nlri: a.nlri, ...(a.rd === undefined ? {} : { rd: a.rd }) }}
              at={a.first_seen}
            />{" "}
            <span className="hint">as it was when this started</span>
          </p>
        )}
        <p className="hint">
          Started {stamp(a.first_seen)}, last seen {ago(a.last_seen)}, {plural(a.occurrences, "time")}
          {a.status === "acknowledged" && `. Acknowledged by ${a.updated_by ?? "someone"}`}
        </p>
        <details>
          <summary>Evidence</summary>
          <dl className="facts">
            {Object.entries((a.details ?? {}) as Record<string, unknown>).map(([k, v]) => (
              <div className="fact" key={k}>
                <dt>{label(k)}</dt>
                <dd>{show(v)}</dd>
              </div>
            ))}
          </dl>
        </details>
        {update.error !== null && <Notice tone="critical">{errorText(update.error)}</Notice>}
      </div>
      {operator && (
        <div className="actions">
          {a.status === "open" && (
            <button type="button" disabled={update.isPending} onClick={() => update.mutate("acknowledged")}>
              Acknowledge
            </button>
          )}
          <button
            type="button"
            disabled={update.isPending}
            onClick={() => update.mutate(a.status === "resolved" ? "open" : "resolved")}
          >
            {a.status === "resolved" ? "Reopen" : "Resolve"}
          </button>
        </div>
      )}
    </li>
  );
}

const WHOSE = [
  ["all", "Everything"],
  ["mine", "Only my networks"],
] as const;

/** Whose routes the detectors look at, and which prefixes are ours. */
function Whose({ of }: { of: AnomalyScope }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [text, setText] = useState(of.prefixes.join("\n"));
  const prefixes = text.split(/[\s,]+/).filter(Boolean);
  const save = useMutation({
    mutationFn: (scope: AnomalyScope["scope"]) =>
      call(client.PUT("/api/v1/anomalies/scope", { body: { scope, prefixes } })),
    onSuccess: () => queries.invalidateQueries(),
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate(of.scope);
  };
  const nothing = of.networks.length === 0 && of.prefixes.length === 0;
  return (
    <form className="whose" onSubmit={submit}>
      <h2>Whose routes to watch</h2>
      {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
      {operator ? (
        <Choice label="Whose routes to watch" value={of.scope} options={WHOSE} onChange={(v) => save.mutate(v)} />
      ) : (
        <p>{WHOSE.find(([v]) => v === of.scope)?.[1]}</p>
      )}
      <p className="hint">
        With only your networks, routes of others raise nothing. If somebody else announces a prefix of yours, or a part
        of it, you still hear of that. Checks of your own routers and sessions always run.
      </p>
      {of.scope === "mine" && nothing && (
        <Notice tone="warning">Nothing is marked as yours yet, so these checks find nothing.</Notice>
      )}
      <h3>My AS numbers</h3>
      <p>
        {of.networks.length === 0
          ? "None yet"
          : of.networks
              .map(
                (n) => (n.first === n.last ? `AS${n.first}` : `AS${n.first} to AS${n.last}`) + (n.name && ` ${n.name}`),
              )
              .join(", ")}
        . <Link to="/as-names">Mark them under AS names</Link>
      </p>
      <p className="hint">Whatever they announce counts as yours.</p>
      <Field
        label="My other prefixes"
        hint="One prefix per line. Add what is yours but announced by another AS, such as space of customers. Smaller prefixes inside them count too"
      >
        {(id, describedBy) => (
          <textarea
            id={id}
            aria-describedby={describedBy}
            rows={4}
            className="addr"
            value={text}
            disabled={!operator}
            placeholder={"198.51.100.0/22\n2001:db8::/32"}
            onChange={(e) => setText(e.target.value)}
          />
        )}
      </Field>
      {operator && (
        <div className="actions start">
          <button type="submit" className="primary" disabled={save.isPending || prefixes.join() === of.prefixes.join()}>
            Save prefixes
          </button>
        </div>
      )}
    </form>
  );
}

/** Chooses what the detectors look for. */
function Watched() {
  const scope = useQuery(scopeQuery);
  const operator = useCan("operator");
  const queries = useQueryClient();
  const kinds = useQuery(kindsQuery);
  const turn = useMutation({
    mutationFn: ({ kind, ...body }: Pick<KindInfo, "kind" | "enabled"> & Partial<Pick<KindInfo, "scope">>) =>
      call(client.PUT("/api/v1/anomalies/kinds/{kind}", { params: { path: { kind } }, body })),
    onSuccess: () => queries.invalidateQueries(),
  });
  return (
    <section>
      <Load of={scope}>{(s) => <Whose key={s.prefixes.join()} of={s} />}</Load>
      <h2>What to watch</h2>
      <p>Turning a kind off resolves its open anomalies and stops its alerts. Changes apply within half a minute.</p>
      {turn.error !== null && <Notice tone="critical">{errorText(turn.error)}</Notice>}
      <Load of={kinds}>
        {(l) => (
          <div className="multiples">
            {KIND_GROUPS.map(([title, members]) => (
              <fieldset key={title} className="switches">
                <legend>{title}</legend>
                {members.map((k) => {
                  const info = l.items.find((x) => x.kind === k);
                  if (info === undefined) return null;
                  return (
                    <div key={k}>
                      <label>
                        <input
                          type="checkbox"
                          role="switch"
                          checked={info.enabled}
                          disabled={!operator || turn.isPending}
                          onChange={(e) => turn.mutate({ kind: k, enabled: e.target.checked })}
                        />
                        <span>
                          {kindName(k)}
                          <span className="hint">{NEEDS[info.needs ?? ""] ?? KINDS[k]?.help}</span>
                        </span>
                      </label>
                      {info.scoped && info.enabled && (
                        <select
                          aria-label={`Whose routes for ${kindName(k)}`}
                          value={info.scope}
                          disabled={!operator || turn.isPending}
                          onChange={(e) =>
                            turn.mutate({ kind: k, enabled: true, scope: e.target.value as KindInfo["scope"] })
                          }
                        >
                          <option value="">As set above</option>
                          {WHOSE.map(([v, name]) => (
                            <option key={v} value={v}>
                              {name}
                            </option>
                          ))}
                        </select>
                      )}
                    </div>
                  );
                })}
              </fieldset>
            ))}
          </div>
        )}
      </Load>
    </section>
  );
}

export function Anomalies() {
  const [choosing, setChoosing] = useState(false);
  const [status, setStatus] = useState<Anomaly["status"]>("open");
  const navigate = useNavigate({ from: "/anomalies" });
  const asked = useSearch({ from: "/anomalies" }).severity ?? "";
  const severity = isSeverity(asked) ? asked : undefined;
  const [kind, setKind] = useState("");
  const [q, setQ] = useState("");
  const [list, pages] = useServerPages<Anomaly>(["anomalies", status, severity, kind, q], async (cursor, limit) => {
    const { items } = await call(
      client.GET("/api/v1/anomalies", {
        params: { query: { ...query({ status, severity, kind, q }), before: Number(cursor), limit } },
      }),
    );
    return { items, next: items.length === limit ? String(items.at(-1)?.id) : undefined };
  });
  return (
    <>
      <div className="head">
        <h1>Anomalies</h1>
        <p>Unusual routing, found by {Object.keys(KINDS).length} kinds of checks.</p>
        <button type="button" aria-expanded={choosing} onClick={() => setChoosing(!choosing)}>
          {choosing ? "Done" : "Choose what to watch"}
        </button>
      </div>
      {choosing && <Watched />}
      <div className="filters">
        <Choice
          label="Status"
          value={status}
          options={[
            ["open", "Open"],
            ["acknowledged", "Acknowledged"],
            ["resolved", "Resolved"],
          ]}
          onChange={setStatus}
        />
        <Choice
          label="Severity"
          value={severity ?? ""}
          options={[
            ["", "Any severity"],
            ["critical", SEVERITY.critical],
            ["warning", SEVERITY.warning],
            ["info", SEVERITY.info],
          ]}
          onChange={(to) => void navigate({ search: query({ severity: to }), replace: true })}
        />
        <SelectField
          label="Kind"
          value={kind}
          options={[["", "All kinds"], ...Object.entries(KINDS).map(([k, v]) => [k, v.name] as const)]}
          onChange={setKind}
        />
        <Finder label="Find" value={q} onChange={setQ} />
      </div>
      <Load of={list} rows={8}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty
              title={
                q !== "" || severity !== undefined || kind !== ""
                  ? "No anomaly matches"
                  : status === "open"
                    ? "Nothing unusual right now"
                    : `No ${status} anomaly`
              }
            >
              <p>
                Hijacks, leaks, flapping routes, lost sessions and {Object.keys(KINDS).length - 4} more kinds are
                watched all the time.
              </p>
            </Empty>
          ) : (
            <>
              <ul className="anomalies">
                {l.items.map((a) => (
                  <Item key={a.id} of={a} />
                ))}
              </ul>
              {(pages.back !== undefined || pages.next !== undefined) && <Pager label="anomalies" of={pages} />}
            </>
          )
        }
      </Load>
    </>
  );
}
