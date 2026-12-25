import type { UseQueryResult } from "@tanstack/react-query";
import { type ReactNode, useEffect, useId, useRef } from "react";
import type { Tone } from "../lib/bgp";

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
  children: (data: T) => ReactNode;
}

/** Shows a query's result, and keeps the last one visible while it reloads. */
export function Load<T>({ of, children }: LoadProps<T>) {
  if (of.data !== undefined) {
    return (
      <div className={of.isPlaceholderData ? "stale" : undefined}>
        {of.error !== null && <Notice tone="critical">Could not refresh: {errorText(of.error)}</Notice>}
        {children(of.data)}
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
}

interface TableProps<T> {
  label: string;
  columns: Column<T>[];
  rows: T[];
  id: (row: T) => string | number;
  selected?: (row: T) => boolean;
  /** Rows with the same value stand together, with a line between groups. */
  group?: (row: T) => string;
}

export function Table<T>({ label, columns, rows, id, selected, group }: TableProps<T>) {
  return (
    <div className="table" role="region" aria-label={label} tabIndex={0}>
      <table>
        <thead>
          <tr>
            {columns.map((c) => (
              <th key={c.head} scope="col" className={c.num === true ? "num" : undefined}>
                {c.head}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => {
            const before = rows[i - 1];
            const first = group === undefined || before === undefined || group(before) !== group(r);
            const look = [selected?.(r) === true && "selected", group !== undefined && first && "rowgroup"].filter(
              Boolean,
            );
            return (
              <tr key={id(r)} className={look.join(" ") || undefined}>
                {columns.map((c) => (
                  <td key={c.head} className={c.num === true ? "num" : c.wide === true ? "wide" : undefined}>
                    {c.cell(r, first)}
                  </td>
                ))}
              </tr>
            );
          })}
        </tbody>
      </table>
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
  onClose: () => void;
  children: ReactNode;
}

/** A modal. The browser traps focus, closes it on Escape and restores focus. */
export function Dialog({ title, onClose, children }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  useEffect(() => {
    const d = ref.current;
    d?.showModal();
    return () => d?.close();
  }, []);
  return (
    <dialog ref={ref} aria-labelledby={id} onCancel={onClose}>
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
