import { type Fleet, query } from "./api";
import { stamp } from "./format";

interface About {
  address?: string | undefined;
  vrf?: string | undefined;
  family?: string | undefined;
  nlri?: string | undefined;
  rd?: string | undefined;
  router?: string | undefined;
}

/** The answer as text. Its link shows this moment, also when somebody opens it next week. */
export function ticket({ headline, points }: Fleet["answer"], about: About, at: string | undefined): string {
  const then = at ?? new Date().toISOString();
  const link = new URL(`/reach?${new URLSearchParams(query({ ...about, at: then }))}`, location.href);
  const where = about.vrf === undefined ? "" : ` in VRF ${about.vrf}`;
  return [
    `${about.address ?? about.nlri ?? ""}${where}, ${stamp(then)}`,
    headline,
    ...points.map((p) => `- ${p.text}`),
    link.href,
  ].join("\n");
}
