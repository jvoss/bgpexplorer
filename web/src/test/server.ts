import { vi } from "vitest";
import recorded from "./recorded.json";

/** Stands in for the server. Answers come from a recording of the lab. */
export interface Sent {
  method: string;
  path: string;
  query: URLSearchParams;
  body: unknown;
}
interface Answer {
  status: number;
  body: unknown;
}
type Handler = (sent: Sent) => unknown;

const answers = recorded as Record<string, unknown>;
let handlers = new Map<string, Handler>();
export let sent: Sent[] = [];

/** Answers one operation differently, for example "GET /routes/routers". */
export function on(operation: string, answer: unknown): void {
  handlers.set(operation, typeof answer === "function" ? (answer as Handler) : () => answer);
}
export const refuse = (status: number, detail: string): Answer & { refused: true } => ({
  refused: true,
  status,
  body: { detail, status },
});
const isRefusal = (v: unknown): v is Answer => typeof v === "object" && v !== null && "refused" in v;

/** What was sent last with a method, for example "PUT". */
export function last(method: string): Sent {
  const s = sent.findLast((x) => x.method === method);
  if (s === undefined) throw new Error(`no ${method} was sent`);
  return s;
}

/** A copy that a test may change. */
// eslint-disable-next-line @typescript-eslint/no-unnecessary-type-parameters -- the caller knows the type
export function recording<T>(operation: string): T {
  if (!(operation in answers)) throw new Error(`nothing recorded for ${operation}`);
  return structuredClone(answers[operation]) as T;
}

const general = (path: string): string => path.replaceAll(/\/\d+(?=\/|$)/g, "/{id}");

export class FakeStream extends EventTarget {
  static readonly CLOSED = 2;
  static all: FakeStream[] = [];
  readyState = 1;
  constructor(readonly url: string) {
    super();
    FakeStream.all.push(this);
    queueMicrotask(() => this.dispatchEvent(new Event("open")));
  }
  close() {
    this.readyState = 2;
  }
  send(change: object) {
    this.dispatchEvent(new MessageEvent("change", { data: JSON.stringify(change) }));
  }
}

export function reset(): void {
  handlers = new Map();
  sent = [];
  FakeStream.all = [];
  vi.stubGlobal("EventSource", FakeStream);
  vi.stubGlobal("fetch", async (input: Request | string) => {
    const r = typeof input === "string" ? new Request(new URL(input, window.location.origin)) : input;
    const url = new URL(r.url);
    const path = url.pathname.replace("/api/v1", "");
    const text = await r.text();
    const s: Sent = {
      method: r.method,
      path,
      query: url.searchParams,
      body: text === "" ? undefined : text.startsWith("{") ? (JSON.parse(text) as unknown) : text,
    };
    sent.push(s);
    const names = [`${r.method} ${path}`, `${r.method} ${general(path)}`];
    const handler = names.map((n) => handlers.get(n)).find((h) => h !== undefined);
    const known = names.find((n) => n in answers);
    let status = 200;
    let body: unknown;
    if (handler !== undefined) {
      body = await handler(s);
      if (isRefusal(body)) ({ status, body } = body);
    } else if (known !== undefined) body = answers[known];
    else if (r.method === "GET") throw new Error(`nothing recorded for ${names[1] ?? path}`);
    if (body === undefined) return new Response(null, { status: 204 });
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
}
