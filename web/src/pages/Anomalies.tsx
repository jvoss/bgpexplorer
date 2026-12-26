import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { type Anomaly, call, client, query } from "../lib/api";
import { KIND_GROUPS, KINDS, kindName, NEEDS, type Tone } from "../lib/bgp";
import { ago, plural, stamp } from "../lib/format";
import { kindsQuery } from "../lib/queries";
import { useServerPages } from "../lib/rows";
import { useCan } from "../lib/session";
import { Choice, Empty, errorText, Finder, Load, Notice, Pager, SelectField, Status } from "../ui/base";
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

/** Chooses what the detectors look for. */
function Watched() {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const kinds = useQuery(kindsQuery);
  const turn = useMutation({
    mutationFn: ({ kind, enabled }: { kind: string; enabled: boolean }) =>
      call(client.PUT("/api/v1/anomalies/kinds/{kind}", { params: { path: { kind } }, body: { enabled } })),
    onSuccess: () => queries.invalidateQueries(),
  });
  return (
    <section>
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
                    <label key={k}>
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
