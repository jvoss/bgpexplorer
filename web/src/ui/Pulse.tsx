import { Link } from "@tanstack/react-router";
import { short } from "../lib/format";
import { MINUTE, useLive } from "../lib/live";
import type { FeedState } from "../lib/feed";
import { useAccess } from "../lib/session";
import { Spark } from "./Spark";

const STATES: Record<FeedState, [name: string, more: string]> = {
  live: ["Live", "Last minute"],
  late: ["Reconnecting", "May be old"],
  paused: ["Paused", "Tab was hidden"],
};

/** The sign differs in shape, not only in color. */
const Sign = ({ of }: { of: FeedState }) => (
  <svg viewBox="0 0 12 12" aria-hidden="true">
    {of === "live" && <circle cx="6" cy="6" r="5" />}
    {of === "late" && <circle cx="6" cy="6" r="4" className="broken" />}
    {of === "paused" && <path d="M4 1.500v9M8 1.500v9" />}
  </svg>
);

/** Whether the page is current, and how much moves in the network. */
export function Pulse({ onLeave }: { onLeave?: () => void }) {
  const { state, rate, minute } = useLive();
  const { full, rate: counted } = useAccess();
  const [name, more] = STATES[state];
  const head = (
    <span className="pulse-state" role="status">
      <Sign of={state} />
      {name}
    </span>
  );
  // The server keeps the number from those who see only some addresses. A zero
  // would claim that the network is quiet.
  if (!counted)
    return (
      <div className={`pulse ${state}`}>
        {head}
        {state !== "live" && <span className="hint">{more}</span>}
      </div>
    );
  const all = (
    <>
      {head}
      <span className="hint">{more}</span>
      <span className="pulse-rate">
        <strong>{short(Math.ceil(rate))}</strong> <span className="hint">changes/s</span>
      </span>
      <Spark label="Changes" values={minute} slots={MINUTE} floor={10} unit="changes a second" />
    </>
  );
  if (!full) return <div className={`pulse ${state}`}>{all}</div>;
  return (
    <Link to="/changes" className={`pulse ${state}`} title="See what changes" {...(onLeave && { onClick: onLeave })}>
      {all}
    </Link>
  );
}
