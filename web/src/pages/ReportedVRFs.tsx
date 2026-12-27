import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, query, type ReportedVRF } from "../lib/api";
import { plural } from "../lib/format";
import { useServerPages } from "../lib/rows";
import { term } from "../lib/scope";
import { useCan } from "../lib/session";
import { Confirm, Load, Status, Table } from "../ui/base";

interface Asked {
  vrf: ReportedVRF;
  what: "open" | "close" | "remove";
}

/** VRFs that nobody has to add, because routers tell of them over BMP. */
export function ReportedVRFs({ find }: { find: string }) {
  const admin = useCan("admin");
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [asked, setAsked] = useState<Asked>();
  const [vrfs, pages] = useServerPages<ReportedVRF>(["reported-vrfs", find], async (after, limit) => {
    const p = await call(client.GET("/api/v1/reported-vrfs", { params: { query: query({ q: find, after, limit }) } }));
    return { items: p.items, total: p.total, next: p.items.length === limit ? p.items.at(-1)?.name : undefined };
  });
  const act = useMutation({
    mutationFn: async ({ vrf: { name }, what }: Asked) => {
      if (what === "remove") await call(client.DELETE("/api/v1/reported-vrfs", { params: { query: { name } } }));
      else await call(client.PUT("/api/v1/reported-vrfs", { body: { name, guests: what === "open" } }));
    },
    onSuccess: async () => {
      setAsked(undefined);
      await queries.invalidateQueries({ queryKey: ["reported-vrfs"] });
    },
  });
  const ask = (vrf: ReportedVRF, what: Asked["what"], text: string) => (
    <button type="button" className="link" onClick={() => setAsked({ vrf, what })}>
      {text} <span className="sr">{vrf.name}</span>
    </button>
  );
  return (
    <>
      {asked !== undefined && (
        <Confirm
          title={
            {
              open: `Open ${asked.vrf.name} to guests?`,
              close: `Close ${asked.vrf.name} to guests?`,
              remove: `Remove ${asked.vrf.name}?`,
            }[asked.what]
          }
          action={{ open: "Open to guests", close: "Close to guests", remove: "Remove" }[asked.what]}
          busy={act.isPending}
          error={act.error}
          onConfirm={() => act.mutate(asked)}
          onClose={() => {
            act.reset();
            setAsked(undefined);
          }}
        >
          {
            {
              open: "Everybody can then look up its routes without signing in, on each router that has a VRF of this name, now or later. The access rule for guests must be on, and its limits on addresses count here too.",
              close: "Guests cannot look up its routes any more. It counts at once.",
              remove:
                "It goes from the routers that do not report it any more, and so do the warnings about its sessions. If a router reports it again, it comes back by itself, closed to guests. The history of its routes stays.",
            }[asked.what]
          }
        </Confirm>
      )}
      <Load of={vrfs}>
        {({ items: rows }) =>
          rows.length === 0 ? null : (
            <section>
              <h2>Reported by your routers</h2>
              <p>Routers tell of these over BMP. You do not have to add them.</p>
              <Table<ReportedVRF>
                label="Reported VRFs"
                rows={rows}
                pages={pages}
                id={(v) => v.name}
                columns={[
                  {
                    head: "Name",
                    cell: (v) => (
                      <Link to="/search" search={{ q: term("vrf", v.name) }}>
                        {v.name}
                      </Link>
                    ),
                  },
                  {
                    head: "Routers",
                    cell: (v) => (
                      <Status tone={v.up === v.routers ? "good" : v.up === 0 ? "critical" : "warning"}>
                        {v.up === v.routers
                          ? plural(v.routers, "router")
                          : v.up === 0
                            ? "No router reports it now"
                            : `${v.up} of ${plural(v.routers, "router")}`}
                      </Status>
                    ),
                  },
                  {
                    head: "Guests",
                    wide: true,
                    cell: (v) =>
                      v.nameless ? (
                        <span className="hint">Closed. The router sends no name, and its number can change</span>
                      ) : v.guests ? (
                        "Can see it"
                      ) : (
                        "Closed"
                      ),
                  },
                  ...(operator
                    ? [
                        {
                          head: "Actions",
                          cell: (v: ReportedVRF) => (
                            <span className="actions start">
                              {admin &&
                                !v.nameless &&
                                (v.guests ? ask(v, "close", "Close to guests") : ask(v, "open", "Open to guests"))}
                              {v.up < v.routers && ask(v, "remove", "Remove")}
                            </span>
                          ),
                        },
                      ]
                    : []),
                ]}
              />
            </section>
          )
        }
      </Load>
    </>
  );
}
