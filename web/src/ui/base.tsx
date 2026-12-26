import type { UseQueryResult } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  useEffect,
  useEffectEvent,
  useId,
  useRef,
  useState,
} from "react";
import { ago, count } from "../lib/format";
import type { Tone } from "../lib/bgp";
import { type Pages, SIZES, useRowSize } from "../lib/rows";
import { useHidden } from "../lib/hidden";
import { Icon } from "./Icon";
import { Menu } from "./Menu";

export const errorText = (e: unknown): string => (e instanceof Error ? e.message : "Something went wrong.");

const ICONS: Record<Tone, string> = {
  good: "M3.5 8.5l3 3 6-7",
  warning: "M8 3v6M8 12.2v.3",
  serious: "M8 3v6M8 12.2v.3",
  critical: "M4 4l8 8M12 4l-8 8",
  neutral: "M4 8h8",
  info: "M8 7v5.5M8 3.7v.3",
};

/** A state, always with a shape and words beside its color. */
export function Status({ tone, children, title }: { tone: Tone; children: ReactNode; title?: string }) {
  return (
    <span className={`status ${tone}`} title={title}>
      <svg viewBox="0 0 16 16" aria-hidden="true">
        <path d={ICONS[tone]} />
      </svg>
      {children}
    </span>
  );
}

/** Copies text. Browsers offer the clipboard only over HTTPS, so there is another way for test systems. */
async function copy(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    const area = document.createElement("textarea");
    area.value = text;
    document.body.append(area);
    area.select();
    // eslint-disable-next-line @typescript-eslint/no-deprecated -- the only way without HTTPS
    const done = document.execCommand("copy");
    area.remove();
    return done;
  }
}

export function Copy({ text, children }: { text: string | (() => string); children: ReactNode }) {
  const [state, setState] = useState<"copied" | "failed">();
  const press = async () => {
    setState((await copy(typeof text === "string" ? text : text())) ? "copied" : "failed");
    setTimeout(() => setState(undefined), 4000);
  };
  return (
    <span className="copy">
      <button type="button" onClick={() => void press()}>
        {children}
      </button>
      <span role="status">
        {state === "copied" && "Copied"}
        {state === "failed" && "The browser did not allow it"}
      </span>
    </span>
  );
}

export function Notice({ tone, children }: { tone: Tone; children: ReactNode }) {
  return (
    <div className={`notice ${tone}`} role={tone === "critical" ? "alert" : "status"}>
      {children}
    </div>
  );
}

export function Empty({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="empty">
      <p className="empty-title">{title}</p>
      {children}
    </div>
  );
}

interface LoadProps<T> {
  of: UseQueryResult<T>;
  /** `stale` says that the data belongs to an earlier question, until the new answer arrives. */
  children: (data: T, stale: boolean) => ReactNode;
  /** A list that is about this long comes. Quiet rows keep its place until then. */
  rows?: number;
}

/** Shows a query's result, and keeps the last one visible while it reloads. */
export function Load<T>({ of, children, rows }: LoadProps<T>) {
  if (of.data !== undefined) {
    return (
      <div className={of.isPlaceholderData ? "stale" : undefined} aria-busy={of.isPlaceholderData}>
        {of.error !== null && <Notice tone="critical">This is the last known state. {errorText(of.error)}</Notice>}
        {children(of.data, of.isPlaceholderData)}
      </div>
    );
  }
  if (of.error !== null) {
    return (
      <Notice tone="critical">
        {errorText(of.error)}{" "}
        <button type="button" className="link" onClick={() => void of.refetch()}>
          Try again
        </button>
      </Notice>
    );
  }
  if (rows !== undefined)
    return (
      <div className="loading rows" role="status" aria-busy="true" aria-label="Loading">
        {Array.from({ length: rows }, (_, i) => (
          <span key={i} className="quiet-row" />
        ))}
      </div>
    );
  return (
    <p className="loading" role="status">
      Loading
    </p>
  );
}

export interface Column<T> {
  head: string;
  /** Renders a cell. `first` tells whether the row starts a group. */
  cell: (row: T, first: boolean) => ReactNode;
  num?: boolean;
  wide?: boolean;
  /** Lets people order the table by this column. */
  sort?: (row: T) => string | number;
  /** What the server calls the order by this column, in a table with `order`. */
  by?: string;
}

/** An order that the server puts the rows in, because it has all of them. */
export interface Order {
  by: string | undefined;
  down: boolean;
  set: (by: string, down: boolean) => void;
}

interface TableProps<T> {
  label: string;
  columns: Column<T>[];
  rows: T[];
  id: (row: T) => string | number;
  selected?: (row: T) => boolean;
  /** Rows with the same value stand together, with a line between groups. */
  group?: (row: T) => string;
  /** The text a filter above the table looks through. */
  find?: (row: T) => string;
  /** For tables that the server hands out page by page. Others are paged here. */
  pages?: Pages;
  /** With pages, the server puts the rows in order: it has all of them. */
  order?: Order;
  /** Chooses a row with a click beside its links, or with the arrow keys. Enter then opens its first link. */
  onPick?: ((row: T) => void) | undefined;
  /** Adds a box to each row, to choose some of them. */
  tick?: Ticks<T> | undefined;
  /** On a phone each row is a card, and every value says what it is. */
  cards?: boolean;
}

export interface Ticks<T> {
  chosen: Set<string | number>;
  toggle: (row: T) => void;
  max: number;
  /** What the box of a row is called. */
  name: (row: T) => string;
}

/** Which columns a table shows. The first says what a row is, so it stays. */
export function ColumnMenu({ label, heads }: { label: string; heads: string[] }) {
  const [hidden, toggle] = useHidden(label);
  return (
    <Menu
      label="Columns"
      className="square"
      face={<Icon name="columns" />}
      items={heads
        .slice(1)
        .map((name) => ({ name, many: true, checked: !hidden.includes(name), act: () => toggle(name) }))}
    />
  );
}

const natural = new Intl.Collator("en", { numeric: true });
const compare = (a: string | number, b: string | number): number =>
  typeof a === "number" && typeof b === "number" ? a - b : natural.compare(String(a), String(b));

export function Pager({ label, of }: { label: string; of: Pages }) {
  const [size, setSize] = useRowSize();
  const last = of.first + of.shown - 1;
  return (
    <div className="pager" role="group" aria-label={`Pages of ${label}`}>
      <label>
        Rows
        <select value={size} onChange={(e) => setSize(Number(e.target.value))}>
          {SIZES.map((n) => (
            <option key={n}>{n}</option>
          ))}
        </select>
      </label>
      <span role="status">
        {of.shown === 0 ? "None" : `${count(of.first)} to ${count(last)}`}
        {of.total !== undefined && ` of ${count(of.total)}`}
      </span>
      <button type="button" className="back" aria-label="Previous page" disabled={!of.back} onClick={of.back}>
        <Icon name="down" />
      </button>
      <button type="button" className="next" aria-label="Next page" disabled={!of.next} onClick={of.next}>
        <Icon name="down" />
      </button>
    </div>
  );
}

export function Table<T>({
  label,
  columns: all,
  rows,
  id,
  selected,
  group,
  find,
  pages,
  order: far,
  onPick,
  tick,
  cards,
}: TableProps<T>) {
  const [hidden] = useHidden(label);
  const columns = all.filter((c, i) => i === 0 || !hidden.includes(c.head));
  const [size] = useRowSize();
  const [text, setText] = useState("");
  const [page, setPage] = useState(0);
  const [order, setOrder] = useState<{ by: string; down: boolean }>();
  const box = useRef<HTMLDivElement>(null);

  const wanted = text.trim().toLowerCase();
  let list = find === undefined || wanted === "" ? rows : rows.filter((r) => find(r).toLowerCase().includes(wanted));
  const by = columns.find((c) => c.head === order?.by)?.sort;
  if (by !== undefined) list = list.toSorted((a, b) => compare(by(a), by(b)) * (order?.down === true ? -1 : 1));

  // Rows can go away while someone looks at the last page.
  const at = Math.min(page, Math.max(0, Math.ceil(list.length / size) - 1));
  const turn = (to: number) => () => {
    setPage(to);
    if (box.current !== null) box.current.scrollTop = 0;
  };
  const visible = pages === undefined ? list.slice(at * size, (at + 1) * size) : list;
  const own: Pages = {
    first: at * size + 1,
    shown: visible.length,
    total: list.length,
    back: at > 0 ? turn(at - 1) : undefined,
    next: (at + 1) * size < list.length ? turn(at + 1) : undefined,
  };
  const small = pages === undefined ? list.length <= SIZES[0] : pages.shown < SIZES[0] && !pages.back;
  const key = (e: KeyboardEvent<HTMLElement>) => {
    if (e.target !== e.currentTarget || onPick === undefined) return;
    const now = visible.findIndex((r) => selected?.(r));
    const tr = (i: number) => box.current?.querySelectorAll<HTMLElement>("tbody > tr")[i];
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (step !== undefined) {
      const to = now < 0 ? 0 : Math.min(visible.length - 1, Math.max(0, now + step));
      const row = visible[to];
      if (row === undefined) return;
      if (to !== now) onPick(row);
      tr(to)?.scrollIntoView({ block: "nearest" });
    } else if (e.key === "Enter" && now >= 0) tr(now)?.querySelector("a")?.click();
    else return;
    e.preventDefault();
  };
  const click = (r: T) => (e: MouseEvent) => {
    if (!(e.target instanceof Element) || e.target.closest("a, button, input, label") !== null) return;
    // Somebody who marks text to copy it does not choose a row.
    if (window.getSelection()?.isCollapsed === false) return;
    onPick?.(r);
  };
  const now = far === undefined ? order : { by: far.by, down: far.down };
  const name = (c: Column<T>) => (far === undefined ? c.sort && c.head : c.by);
  const ordered = (c: Column<T>) =>
    now?.by === undefined || now.by !== name(c) ? undefined : now.down ? "descending" : "ascending";
  const reorder = (by: string, num: boolean) => () => {
    // Numbers are most interesting from the top.
    const down = now?.by === by ? !now.down : num;
    if (far !== undefined) far.set(by, down);
    else setOrder({ by, down });
    setPage(0);
  };
  return (
    <div className={visible.length > SIZES[0] ? "listing long" : "listing"}>
      {find !== undefined && rows.length > 8 && (
        <input
          type="search"
          className="table-find"
          aria-label={`Filter ${label}`}
          placeholder="Filter"
          value={text}
          spellCheck={false}
          onChange={(e) => {
            setText(e.target.value);
            setPage(0);
          }}
        />
      )}
      {/* eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions -- it takes the focus to scroll, and so the arrow keys */}
      <div
        className={["table", cards === true && "cards", onPick !== undefined && "picks"].filter(Boolean).join(" ")}
        role="region"
        aria-label={label}
        tabIndex={0}
        ref={box}
        onKeyDown={key}
      >
        <table>
          <thead>
            <tr>
              {tick !== undefined && (
                <td className="tick">
                  <span className="sr">Compare</span>
                </td>
              )}
              {columns.map((c) => (
                <th key={c.head} scope="col" className={c.num === true ? "num" : undefined} aria-sort={ordered(c)}>
                  {name(c) === undefined ? (
                    c.head
                  ) : (
                    <button type="button" onClick={reorder(name(c) ?? "", c.num === true)}>
                      {c.head}
                    </button>
                  )}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {visible.map((r, i) => {
              const before = visible[i - 1];
              const first = group === undefined || before === undefined || group(before) !== group(r);
              const look = [selected?.(r) === true && "selected", group !== undefined && first && "rowgroup"].filter(
                Boolean,
              );
              return (
                <tr
                  key={id(r)}
                  className={look.join(" ") || undefined}
                  aria-current={onPick !== undefined && selected?.(r) === true ? true : undefined}
                  onClick={onPick === undefined ? undefined : click(r)}
                >
                  {tick !== undefined && (
                    <td className="tick">
                      <label>
                        <input
                          type="checkbox"
                          aria-label={tick.name(r)}
                          checked={tick.chosen.has(id(r))}
                          disabled={!tick.chosen.has(id(r)) && tick.chosen.size >= tick.max}
                          onChange={() => tick.toggle(r)}
                        />
                      </label>
                    </td>
                  )}
                  {columns.map((c) => (
                    <td
                      key={c.head}
                      data-head={c.head}
                      className={c.num === true ? "num" : c.wide === true ? "wide" : undefined}
                    >
                      {c.cell(r, first)}
                    </td>
                  ))}
                </tr>
              );
            })}
            {visible.length === 0 && (
              <tr>
                <td colSpan={columns.length + (tick === undefined ? 0 : 1)} className="quiet">
                  Nothing matches
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      {!small && <Pager label={label} of={pages ?? own} />}
    </div>
  );
}

interface FieldProps {
  label: string;
  hint?: string;
  children: (id: string, describedBy: string | undefined) => ReactNode;
}

export function Field({ label, hint, children }: FieldProps) {
  const id = useId();
  const hintId = hint === undefined ? undefined : `${id}-hint`;
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {children(id, hintId)}
      {hint !== undefined && (
        <p className="hint" id={hintId}>
          {hint}
        </p>
      )}
    </div>
  );
}

interface TextProps {
  label: string;
  hint?: string;
  value: string;
  onChange: (v: string) => void;
  type?: "text" | "password" | "number" | "url";
  required?: boolean;
  autoComplete?: string;
  placeholder?: string;
  pattern?: string;
  maxLength?: number;
}

export function TextField({ label, hint, value, onChange, type = "text", ...rest }: TextProps) {
  return (
    <Field label={label} {...(hint === undefined ? {} : { hint })}>
      {(id, by) => (
        <input
          id={id}
          aria-describedby={by}
          type={type}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          {...rest}
        />
      )}
    </Field>
  );
}

interface SelectProps<T extends string> {
  label: string;
  hint?: string;
  value: T;
  options: readonly (readonly [T, string])[];
  onChange: (v: T) => void;
}

export function SelectField<T extends string>({ label, hint, value, options, onChange }: SelectProps<T>) {
  return (
    <Field label={label} {...(hint === undefined ? {} : { hint })}>
      {(id, by) => (
        <select id={id} aria-describedby={by} value={value} onChange={(e) => onChange(e.target.value as T)}>
          {options.map(([v, name]) => (
            <option key={v} value={v}>
              {name}
            </option>
          ))}
        </select>
      )}
    </Field>
  );
}

interface DialogProps {
  title: string;
  className?: string;
  onClose: () => void;
  children: ReactNode;
}

/** A modal. The browser traps focus, closes it on Escape and restores focus. */
export function Dialog({ title, className, onClose, children }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  useEffect(() => {
    const d = ref.current;
    d?.showModal();
    return () => d?.close();
  }, []);
  return (
    <dialog ref={ref} className={className} aria-labelledby={id} onCancel={onClose}>
      <h2 id={id}>{title}</h2>
      {children}
    </dialog>
  );
}

interface ConfirmProps {
  title: string;
  action: string;
  busy: boolean;
  error: unknown;
  onConfirm: () => void;
  onClose: () => void;
  children: ReactNode;
}

export function Confirm({ title, action, busy, error, onConfirm, onClose, children }: ConfirmProps) {
  return (
    <Dialog title={title} onClose={onClose}>
      <p>{children}</p>
      {error !== null && <Notice tone="critical">{errorText(error)}</Notice>}
      <div className="actions">
        <button type="button" onClick={onClose}>
          Cancel
        </button>
        <button type="button" className="danger" disabled={busy} onClick={onConfirm}>
          {action}
        </button>
      </div>
    </Dialog>
  );
}

interface FinderProps {
  label: string;
  placeholder?: string;
  value: string;
  onChange: (v: string) => void;
}
/** A filter that is applied while typing, once the typing pauses. */
export function Finder({ label, placeholder, value, onChange }: FinderProps) {
  const [text, setText] = useState(value);
  const send = useEffectEvent(onChange);
  useEffect(() => {
    if (text.trim() === value) return;
    const id = setTimeout(() => send(text.trim()), 250);
    return () => clearTimeout(id);
  }, [text, value]);
  return (
    <Field label={label}>
      {(id) => (
        <input
          id={id}
          type="search"
          placeholder={placeholder}
          value={text}
          spellCheck={false}
          onChange={(e) => setText(e.target.value)}
        />
      )}
    </Field>
  );
}

/** One choice out of a few, as a row of buttons. */
export function Choice<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  label: string;
  value: T;
  options: readonly (readonly [T, string])[];
  onChange: (v: T) => void;
}) {
  return (
    <div className="choice" role="group" aria-label={label}>
      {options.map(([v, name]) => (
        <button key={v} type="button" aria-pressed={v === value} onClick={() => onChange(v)}>
          {name}
        </button>
      ))}
    </div>
  );
}

/** How old totals are that the server prepares, because they take a look at every route. */
export function Counted({ at }: { at: string }) {
  return <p className="hint">Counted {ago(at)}.</p>;
}
