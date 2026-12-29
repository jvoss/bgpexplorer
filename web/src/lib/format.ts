const number = new Intl.NumberFormat("en-US");
const compact = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 });

export const count = (n: number): string => number.format(n);
export const short = (n: number): string => (n < 10_000 ? number.format(n) : compact.format(n));
export const plural = (n: number, one: string, many = `${one}s`): string => `${count(n)} ${n === 1 ? one : many}`;

export function bytes(n: number): string {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000;
    i++;
  }
  return `${n < 10 && i > 0 ? n.toFixed(1) : Math.round(n)} ${units[i] ?? ""}`;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const two = (n: number): string => String(n).padStart(2, "0");

/** Clock time in UTC, which is what routers log. */
export function clock(t: string | number | Date): string {
  const d = new Date(t);
  return `${two(d.getUTCHours())}:${two(d.getUTCMinutes())}:${two(d.getUTCSeconds())}`;
}

export function day(t: string | number | Date): string {
  const d = new Date(t);
  return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()] ?? ""}`;
}

export const stamp = (t: string | number | Date): string => `${day(t)} ${clock(t)} UTC`;

/** When something began that may still go on: the time, and the day if that was not today. */
export function since(t: string, now = Date.now()): string {
  const time = clock(t).slice(0, 5);
  return day(t) === day(now) ? time : `${day(t)} ${time}`;
}

export function ago(t: string | number | Date, now = Date.now()): string {
  const s = Math.max(0, Math.round((now - new Date(t).getTime()) / 1000));
  return `${lasting(s * 1000)} ago`;
}

/** How long something took, in one unit. */
export function lasting(ms: number): string {
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min`;
  if (s < 86_400) return `${Math.floor(s / 3600)} h`;
  return plural(Math.floor(s / 86_400), "day");
}

/** Whether something changed so lately that it deserves a second look: less than ten minutes ago. */
export const isRecent = (t: string | number | Date, now = Date.now()): boolean =>
  now - new Date(t).getTime() < 10 * 60_000;

/** Value for a datetime-local input, read as UTC. */
export const toInput = (t: string | number | Date): string => new Date(t).toISOString().slice(0, 19);

/** Reads a datetime-local value as UTC. */
export function fromInput(v: string): string | undefined {
  const d = new Date(`${v}Z`);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}
