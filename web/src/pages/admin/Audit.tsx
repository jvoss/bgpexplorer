import { useNavigate, useSearch } from "@tanstack/react-router";
import { type AuditEntry, call, client, query } from "../../lib/api";
import { stamp } from "../../lib/format";
import { useServerPages } from "../../lib/rows";
import { Empty, Finder, Load, Table } from "../../ui/base";

const text = (detail: unknown): string => {
  if (typeof detail !== "object" || detail === null) return "";
  return Object.entries(detail)
    .map(([k, v]) => `${k}: ${typeof v === "string" ? v : JSON.stringify(v)}`)
    .join(", ");
};

export function Audit() {
  const { who = "", action = "" } = useSearch({ from: "/admin/$part" });
  const navigate = useNavigate({ from: "/admin/$part" });
  const set = (part: Record<string, string>) =>
    void navigate({ search: (s) => query({ ...s, ...part }), replace: true });
  const [log, pages] = useServerPages<AuditEntry>(["audit", who, action], async (before, limit) => {
    const p = await call(
      client.GET("/api/v1/audit", {
        params: { query: query({ who, action, before: before === "" ? undefined : Number(before), limit }) },
      }),
    );
    return { items: p.items, next: p.items.length === limit ? String(p.items.at(-1)?.id) : undefined };
  });
  return (
    <section>
      <div className="head">
        <h2>Audit log</h2>
        <p>Every sign-in and every change, newest first.</p>
      </div>
      <div className="filters">
        <Finder label="Who" placeholder="Exact name" value={who} onChange={(v) => set({ who: v })} />
        <Finder
          label="Action"
          placeholder="For example login.failed"
          value={action}
          onChange={(v) => set({ action: v })}
        />
      </div>
      <Load of={log}>
        {({ items }) =>
          items.length === 0 ? (
            <Empty title="Nothing recorded for this" />
          ) : (
            <Table<AuditEntry>
              label="Audit log"
              rows={items}
              pages={pages}
              id={(e) => e.id}
              columns={[
                { head: "Time", cell: (e) => stamp(e.time) },
                {
                  head: "Who",
                  cell: (e) => (
                    <button type="button" className="link" onClick={() => set({ who: e.actor })}>
                      {e.actor}
                    </button>
                  ),
                },
                {
                  head: "Action",
                  cell: (e) => (
                    <button type="button" className="link" onClick={() => set({ action: e.action })}>
                      {e.action}
                    </button>
                  ),
                },
                { head: "Target", cell: (e) => e.target },
                { head: "Details", wide: true, cell: (e) => <span className="raw">{text(e.detail)}</span> },
                { head: "Address", cell: (e) => <span className="addr">{e.ip}</span> },
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}
