import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { call, client, type ListedRoute, query, type Route } from "../lib/api";
import { clock, lasting } from "../lib/format";
import { fields, read } from "../lib/versions";
import { Load } from "./base";
import { Differences } from "./Differences";
import { type Destination, routerQuery } from "./Inspector";
import { Facts } from "./RoutePanel";

/** Around a change, because the last router may follow a little later. */
const AROUND = 2000;

const Section = ({ children }: { children: ReactNode }) => (
  <section aria-label="What changed">
    <h3>What changed</h3>
    {children}
  </section>
);

/** One change of the live list: what the router had before, and what it has since. */
export function Changed({ of: r }: { of: ListedRoute }) {
  const time = new Date(r.time).getTime();
  const found = useQuery({
    queryKey: ["versions", "one", r.id],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/versions", {
          params: {
            query: {
              ...query({ rd: r.rd }),
              family: r.family,
              nlri: r.nlri,
              router: r.router_name,
              from: new Date(time - AROUND).toISOString(),
              to: new Date(time + AROUND).toISOString(),
              limit: 20,
            },
          },
        }),
      ),
    staleTime: Infinity,
  });
  return (
    <Section>
      <p className="hint">
        On {r.router_name} at {clock(r.time)} UTC
      </p>
      <Load of={found}>
        {({ items }) => {
          const one =
            items.find((v) => v.route.id === r.id) ??
            items.find((v) => (v.kind === "withdrawn") === (r.kind === "withdraw"));
          const v = one && read(one);
          if (v === undefined)
            return r.kind === "withdraw" ? (
              <p>It was withdrawn. What it was before is not known.</p>
            ) : (
              <>
                <p>It was sent again without a difference.</p>
                <Facts of={r} about={undefined} />
              </>
            );
          const lasted = v.lasted_seconds === undefined ? "" : ` after ${lasting(v.lasted_seconds * 1000)}`;
          if (v.kind === "withdrawn")
            return (
              <>
                <p>
                  Withdrawn{lasted}.{v.before !== undefined && " Until then it was:"}
                </p>
                {v.before !== undefined && <Facts of={v.before} about={undefined} />}
              </>
            );
          return (
            <>
              {v.fields.length > 0 ? (
                <Differences of={v.fields} before="Before" after="After" />
              ) : (
                <p>{v.kind === "back" ? "Announced again, as it was." : "Nothing is known of before."}</p>
              )}
              <Facts of={r} about="Since this change" />
            </>
          );
        }}
      </Load>
    </Section>
  );
}

interface BetweenProps {
  target: Destination;
  router: string;
  from: string;
  to: string | undefined;
}

/** The route of one router at two times. */
export function Between({ target, router, from, to }: BetweenProps) {
  const before = useQuery(routerQuery(target, router, from));
  const after = useQuery(routerQuery(target, router, to));
  return (
    <Section>
      <p className="hint">On {router}</p>
      <Load of={before}>
        {(b) => <Load of={after}>{(a) => <Pair before={b.selected[0]} after={a.selected[0]} />}</Load>}
      </Load>
    </Section>
  );
}

function Pair({ before, after }: { before: Route | undefined; after: Route | undefined }) {
  if (before === undefined && after === undefined) return <p>It is not the route in use at either time.</p>;
  if (before === undefined) return after && <Facts of={after} about="Added. Since then:" />;
  if (after === undefined) return <Facts of={before} about="Removed. Until then:" />;
  const differ = fields(before, after);
  return differ.length === 0 ? (
    <p>The route in use has the same attributes at both times.</p>
  ) : (
    <Differences of={differ} before="Before" after="After" />
  );
}
