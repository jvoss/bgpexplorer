import { createContext, type ReactNode, useContext, useEffect, useState } from "react";
import type { Moment } from "./api";

const NONE: Moment[] = [];
const Moments = createContext<Moment[]>(NONE);
const Tell = createContext<(m: Moment[]) => void>(() => undefined);

/** Carries the changes of the route on the page up to the top bar, which steps through them. */
export function MomentsProvider({ children }: { children: ReactNode }) {
  const [moments, setMoments] = useState(NONE);
  return (
    <Tell value={setMoments}>
      <Moments value={moments}>{children}</Moments>
    </Tell>
  );
}

/** The changes of the route on the page, newest first. Empty on other pages. */
export const useMoments = (): Moment[] => useContext(Moments);

export function useTellMoments(moments: Moment[] | undefined): void {
  const tell = useContext(Tell);
  useEffect(() => {
    tell(moments ?? NONE);
    return () => tell(NONE);
  }, [tell, moments]);
}

/** The change before a moment and the one after it. */
export function neighbors(moments: Moment[], at: number): { earlier?: string; later?: string } {
  const time = (m: Moment) => new Date(m.time).getTime();
  const earlier = moments.find((m) => time(m) < at - 1)?.time;
  const later = moments.findLast((m) => time(m) > at + 1)?.time;
  return { ...(earlier !== undefined && { earlier }), ...(later !== undefined && { later }) };
}
