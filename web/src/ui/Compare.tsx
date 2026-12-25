import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { useId, useState } from "react";
import { call, client, query, type View, without } from "../lib/api";
import { useASLabels } from "../lib/asnames";
import { exitName } from "../lib/bgp";
import { timed } from "../lib/live";
import { Field, Load, Table } from "./base";
import type { Destination } from "./Inspector";
import { ASPath } from "./route";

interface Props {
  target: Destination;
  router: string;
  others: string[];
  at: string | undefined;
}

/** Tells why two routers do not do the same. */
export function Compare({ target, router, others, at }: Props) {
  const { with: other } = useSearch({ from: "/reach" });
  const navigate = useNavigate({ from: "/reach" });
  const [text, setText] = useState(other ?? "");
  const names = useId();
  const on = other !== undefined && other !== router;
  const found = useQuery({
    queryKey: ["compare", target, router, other, at],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/compare", {
          params: { query: { ...query({ ...target, at }), router, with: other ?? "" } },
        }),
      ),
    enabled: on,
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  const pick = (v: string) => {
    setText(v);
    if (others.includes(v) || v === "")
      void navigate({
        search: (s) => (v === "" ? without(s, "with") : { ...s, with: v }),
        replace: true,
        resetScroll: false,
      });
  };
  return (
    <section>
      <div className="head">
        <h2>Why does another router differ?</h2>
      </div>
      <div className="filters">
        <Field label={`Compare ${router} with`}>
          {(id) => (
            <input
              id={id}
              type="search"
              list={names}
              placeholder="Name of a router"
              value={text}
              spellCheck={false}
              autoComplete="off"
              onChange={(e) => pick(e.target.value)}
            />
          )}
        </Field>
        <datalist id={names}>
          {others
            .filter((o) => o !== router)
            .slice(0, 1000)
            .map((o) => (
              <option key={o} value={o} />
            ))}
        </datalist>
      </div>
      {on && (
        <Load of={found}>
          {(c) => (
            <>
              <p className="verdict">{c.headline}</p>
              {c.reasons.length > 0 && (
                <ul className="reasons">
                  {c.reasons.map((r) => (
                    <li key={r}>{r}</li>
                  ))}
                </ul>
              )}
              <Both of={c.routers} />
            </>
          )}
        </Load>
      )}
    </section>
  );
}

function Both({ of }: { of: View[] }) {
  const as = useASLabels(of.map((v) => v.exit.neighbor_as ?? 0));
  return (
    <Table<View>
      label="Both routers"
      rows={of}
      id={(v) => v.router}
      columns={[
        { head: "Router", cell: (v) => v.router },
        { head: "Leaves through", cell: (v) => exitName(v.exit, as) },
        { head: "Matching route", cell: (v) => v.prefix },
        {
          head: "AS path",
          wide: true,
          cell: (v) => (v.selected[0] === undefined ? "No route" : <ASPath route={v.selected[0]} />),
        },
        { head: "Next hop", cell: (v) => <span className="addr">{v.selected[0]?.next_hop}</span> },
        { head: "Local pref", num: true, cell: (v) => v.selected[0]?.local_pref ?? "" },
        { head: "MED", num: true, cell: (v) => v.selected[0]?.med ?? "" },
      ]}
    />
  );
}
