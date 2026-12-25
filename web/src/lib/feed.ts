import type { components } from "../gen/api";

export type Change = components["schemas"]["Update"];
/** paused: the tab was hidden for long. late: the server has not answered for a while. */
export type FeedState = "live" | "late" | "paused";

interface Listener {
  /** `again` tells that changes may have been missed. */
  open: (again: boolean) => void;
  change: (c: Change) => void;
  state: (s: FeedState) => void;
  /** The server refused the stream, for example because the session ended. */
  refused: () => void;
}

const SILENCE = 50_000; // The server sends a beat every 20 s.
const PATIENCE = 4_000;
const HIDDEN = 60_000;
const SLOWEST = 30_000;

/** Follows the server's changes until the returned function is called. */
export function follow(watch: string, on: Listener): () => void {
  let source: EventSource | undefined;
  let opened = false;
  let wait = 2_000;
  let watchdog = 0;
  let late = 0;
  let retry = 0;
  let hidden = 0;

  const close = () => {
    source?.close();
    source = undefined;
    for (const t of [watchdog, late, retry]) window.clearTimeout(t);
    late = 0;
  };
  const again = () => {
    close();
    late = window.setTimeout(() => on.state("late"), PATIENCE);
    retry = window.setTimeout(start, wait);
    wait = Math.min(2 * wait, SLOWEST);
  };
  // A connection can die without a word. Then the beats stop.
  const alive = () => {
    window.clearTimeout(watchdog);
    watchdog = window.setTimeout(again, SILENCE);
  };
  const start = () => {
    const s = new EventSource(`/api/v1/stream${watch === "" ? "" : `?watch=${encodeURIComponent(watch)}`}`);
    source = s;
    s.addEventListener("open", () => {
      window.clearTimeout(late);
      late = 0;
      wait = 2_000;
      on.state("live");
      on.open(opened);
      opened = true;
      alive();
    });
    s.addEventListener("beat", alive);
    s.addEventListener("change", (e: MessageEvent<string>) => {
      alive();
      on.change(JSON.parse(e.data) as Change);
    });
    s.addEventListener("error", () => {
      if (s.readyState === EventSource.CLOSED) {
        on.refused();
        again();
      } else if (late === 0) {
        late = window.setTimeout(() => on.state("late"), PATIENCE);
      }
    });
  };
  // Browsers allow few connections per server, so forgotten tabs give theirs up.
  const visibility = () => {
    window.clearTimeout(hidden);
    if (document.hidden) {
      hidden = window.setTimeout(() => {
        close();
        on.state("paused");
      }, HIDDEN);
    } else if (source === undefined && retry !== 0) {
      close();
      start();
    } else if (source === undefined) {
      start();
    }
  };
  document.addEventListener("visibilitychange", visibility);
  start();
  return () => {
    window.clearTimeout(hidden);
    document.removeEventListener("visibilitychange", visibility);
    close();
  };
}
