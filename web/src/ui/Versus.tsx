import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { call, client, query, type Summary, type View } from "../lib/api";
import { timed } from "../lib/live";
import { Load } from "./base";
import type { Destination } from "./Inspector";
import { type Option, Pick } from "./Pick";
import { Sides } from "./Sides";

interface VersusProps {
  target: Destination;
  view: View;
  at: string | undefined;
  /** All routers of the destination, to choose from. */
  routers: Summary[];
  other: string | undefined;
  onOther: (router: string | undefined) => void;
}

/** What is worth comparing comes first: neighbors in the same place, and of those the ones that decided otherwise. */
export function rivals(routers: Summary[], name: string, text: string): Option[] {
  const me = routers.find((r) => r.router === name);
  const here = (r: Summary) => r.location !== "" && r.location === me?.location;
  const another = (r: Summary) => r.path !== me?.path || r.exit !== me.exit;
  const wanted = text.trim().toLowerCase();
  const rank = (r: Summary) =>
    (wanted !== "" && r.router.toLowerCase().startsWith(wanted) ? 0 : 4) + (here(r) ? 0 : 2) + (another(r) ? 0 : 1);
  return routers
    .filter((r) => r.router !== name && `${r.router} ${r.location}`.toLowerCase().includes(wanted))
    .toSorted((a, b) => rank(a) - rank(b))
    .map((r) => ({
      name: r.router,
      hint: [here(r) ? "same location" : r.location, another(r) ? "other route" : ""].filter(Boolean).join(", "),
    }));
}

/** One router beside another. The second is chosen where its column begins. */
export function Versus({ target, view, at, routers, other, onOther }: VersusProps) {
  const [text, setText] = useState("");
  const on = other !== undefined && other !== view.router;
  const found = useQuery({
    queryKey: ["compare", target, view.router, other, at],
    queryFn: () =>
      call(
        client.GET("/api/v1/routes/compare", {
          params: { query: { ...query({ ...target, at }), router: view.router, with: other ?? "" } },
        }),
      ),
    enabled: on,
    placeholderData: keepPreviousData,
    ...timed(at),
  });
  const heads = [
    view.router,
    <Pick
      key="pick"
      bare
      label={`Compare ${view.router} with`}
      placeholder="Choose a router"
      value={on ? other : undefined}
      options={rivals(routers, view.router, text)}
      text={text}
      onText={setText}
      onPick={onOther}
    />,
  ];
  if (!on || found.data === undefined)
    return (
      <>
        {found.error !== null && <Load of={found}>{() => null}</Load>}
        <Sides of={[view]} heads={heads} />
      </>
    );
  return (
    <>
      <div className="why">
        <p>{found.data.headline}</p>
        {found.data.reasons.map((r) => (
          <p key={r}>{r}</p>
        ))}
      </div>
      <Sides of={found.data.routers} heads={heads} />
    </>
  );
}
