import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { type Anomaly, call, client, query } from "../lib/api";
import { KINDS, kindName, type Tone } from "../lib/bgp";
import { ago, plural, stamp } from "../lib/format";
import { useCan } from "../lib/session";
import { Choice, Empty, errorText, Load, Notice, SelectField, Status } from "../ui/base";
import { RouteLink } from "../ui/route";

export const tone = (severity: string): Tone =>
  severity === "critical" ? "critical" : severity === "warning" ? "warning" : "info";

const SEVERITY: Record<Anomaly["severity"], string> = { critical: "Critical", warning: "Warning", info: "Notice" };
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

export function Anomalies() {
  const [status, setStatus] = useState<Anomaly["status"]>("open");
  const [kind, setKind] = useState("");
  const list = useQuery({
    queryKey: ["anomalies", status, kind],
    queryFn: () => call(client.GET("/api/v1/anomalies", { params: { query: query({ status, kind, limit: 100 }) } })),
    refetchInterval: 10_000,
    placeholderData: keepPreviousData,
  });
  return (
    <>
      <div className="head">
        <h1>Anomalies</h1>
      </div>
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
        <SelectField
          label="Kind"
          value={kind}
          options={[["", "All kinds"], ...Object.entries(KINDS).map(([k, v]) => [k, v.name] as const)]}
          onChange={setKind}
        />
      </div>
      <Load of={list}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title={status === "open" ? "Nothing unusual right now" : `No ${status} anomaly`}>
              <p>
                Hijacks, leaks, flapping routes, lost sessions and {Object.keys(KINDS).length - 4} more kinds are
                watched all the time.
              </p>
            </Empty>
          ) : (
            <ul className="anomalies">
              {l.items.map((a) => (
                <Item key={a.id} of={a} />
              ))}
            </ul>
          )
        }
      </Load>
    </>
  );
}
