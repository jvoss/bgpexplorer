import { type KeyboardEvent, useId, useState } from "react";
import { stepTo } from "./Suggest";

export interface Option {
  name: string;
  hint?: string;
}

interface PickProps {
  label: string;
  /** The label stands elsewhere, as in the head of a column. */
  bare?: boolean;
  placeholder: string;
  value: string | undefined;
  /** What fits a text, the most useful first. An empty text asks what to offer before anybody types. */
  options: Option[];
  text: string;
  onText: (text: string) => void;
  onPick: (name: string | undefined) => void;
}

/** So many choices are shown. Typing is quicker than reading more. */
const MOST = 8;

/** One name out of hundreds: a field that narrows them down while typing. */
export function Pick({ label, bare = false, placeholder, value, options, text, onText, onPick }: PickProps) {
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const id = useId();
  const shown = options.slice(0, MOST);
  const close = () => {
    setOpen(false);
    setActive(-1);
    onText("");
  };
  const pick = (name: string | undefined) => {
    close();
    onPick(name);
  };
  const key = (e: KeyboardEvent) => {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (step !== undefined) {
      if (!open) setOpen(true);
      else setActive(stepTo(active, step, shown.length));
    } else if (e.key === "Escape" && open) close();
    else if (e.key === "Enter" && open) {
      // Whoever has typed enough means the first one.
      const o = shown[active] ?? (text === "" ? undefined : shown[0]);
      if (o !== undefined) pick(o.name);
    } else return;
    e.preventDefault();
  };
  return (
    <div className="pick">
      {!bare && <label htmlFor={id}>{label}</label>}
      {/* eslint-disable-next-line jsx-a11y/no-static-element-interactions -- only notices that the focus has left the field and its list */}
      <div
        className="pick-box"
        onBlur={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget)) close();
        }}
      >
        <input
          id={id}
          type="search"
          role="combobox"
          aria-label={bare ? label : undefined}
          aria-expanded={open}
          aria-controls={`${id}-list`}
          aria-autocomplete="list"
          aria-activedescendant={open && active >= 0 ? `${id}-${active}` : undefined}
          placeholder={open ? (value ?? placeholder) : placeholder}
          value={open ? text : (value ?? "")}
          spellCheck={false}
          autoComplete="off"
          onFocus={() => setOpen(true)}
          onClick={() => setOpen(true)}
          onChange={(e) => {
            onText(e.target.value);
            setActive(-1);
            setOpen(true);
          }}
          onKeyDown={key}
        />
        <div id={`${id}-list`} className="suggestions" role="listbox" aria-label={`${label}, choices`} hidden={!open}>
          {value !== undefined && text === "" && (
            <button type="button" role="option" aria-selected={false} tabIndex={-1} onClick={() => pick(undefined)}>
              <span>{placeholder}</span>
            </button>
          )}
          {shown.map((o, i) => (
            <button
              key={o.name}
              id={`${id}-${i}`}
              type="button"
              role="option"
              tabIndex={-1}
              aria-selected={i === active}
              onPointerEnter={() => setActive(i)}
              onClick={() => pick(o.name)}
            >
              <span>{o.name}</span>
              <span className="hint">{o.hint}</span>
            </button>
          ))}
          {options.length === 0 && <p role="presentation">Nothing has this name</p>}
          {options.length > MOST && <p role="presentation">More match. Type to narrow them down.</p>}
        </div>
      </div>
    </div>
  );
}
