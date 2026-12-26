import { type KeyboardEvent, type SubmitEvent, useEffect, useId, useRef, useState } from "react";
import type { Suggestion } from "../lib/api";
import { terms } from "../lib/scope";
import { useAccess } from "../lib/session";
import { add, drop, namesTable, setTable, tableOf } from "../lib/terms";
import { Choice } from "./base";
import { Icon } from "./Icon";
import { Popover } from "./Popover";
import { stepTo, Suggestions, useSuggestions } from "./Suggest";

interface FiltersProps {
  q: string;
  onChange: (q: string) => void;
}

/** The terms of a search, one by one, so that nobody has to edit the text of it. */
export function Filters({ q, onChange }: FiltersProps) {
  const { global, full, vrfs } = useAccess();
  const tabs = full || (global && vrfs.length > 0);
  const table = tableOf(q);
  const other = table === undefined && terms(q).some(namesTable);
  return (
    <>
      {tabs && (
        <Choice
          label="Routing tables"
          value={other ? "" : (table ?? "all")}
          options={[
            ["all", "All tables"],
            ["global", "Global"],
            ["vpn", "VRFs"],
          ]}
          onChange={(t) => onChange(setTable(q, t === "global" || t === "vpn" ? t : undefined))}
        />
      )}
      {terms(q).map((t, i) =>
        tabs && table !== undefined && namesTable(t) ? null : (
          <Chip key={`${t} ${i}`} term={t} onRemove={() => onChange(drop(q, i))} />
        ),
      )}
      <AddFilter onAdd={(t) => onChange(add(q, t))} />
    </>
  );
}

function Chip({ term, onRemove }: { term: string; onRemove: () => void }) {
  const [, key, value = ""] = /^([a-z]+):(.*)$/i.exec(term) ?? [undefined, undefined, term];
  const shown = value.replaceAll('"', "");
  return (
    <span className="chip">
      {key !== undefined && <span className="hint">{key}</span>}
      <span className="addr">{shown}</span>
      <button type="button" aria-label={["Remove", key, shown].filter(Boolean).join(" ")} onClick={onRemove}>
        <Icon name="close" />
      </button>
    </span>
  );
}

const AddFilter = ({ onAdd }: { onAdd: (term: string) => void }) => (
  <Popover
    label="Add filter"
    look="adding"
    face={
      <>
        <Icon name="plus" />
        Add filter
      </>
    }
  >
    {(close) => (
      <OneFilter
        onAdd={(t) => {
          close();
          onAdd(t);
        }}
      />
    )}
  </Popover>
);

function OneFilter({ onAdd }: { onAdd: (term: string) => void }) {
  const [text, setText] = useState("");
  const [active, setActive] = useState(-1);
  const input = useRef<HTMLInputElement>(null);
  const id = useId();
  const options = useSuggestions(text, true);
  useEffect(() => input.current?.focus(), []);

  const type = (value: string) => {
    setText(value);
    setActive(-1);
  };
  /** A key waits for its value. Anything else is complete. */
  const pick = (o: Suggestion) => {
    if (o.term.endsWith(":")) {
      type(o.term);
      input.current?.focus();
    } else onAdd(o.term);
  };
  const key = (e: KeyboardEvent) => {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    const chosen = options[active];
    if (step !== undefined) setActive(stepTo(active, step, options.length));
    else if (e.key === "Enter" && chosen !== undefined) pick(chosen);
    else return;
    e.preventDefault();
  };
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    if (text.trim() !== "" && !text.trim().endsWith(":")) onAdd(text.trim());
  };
  return (
    <form onSubmit={submit}>
      <input
        ref={input}
        role="combobox"
        aria-label="Filter"
        aria-expanded={options.length > 0}
        aria-controls={id}
        aria-autocomplete="list"
        aria-activedescendant={active >= 0 ? `${id}-${active}` : undefined}
        placeholder="vrf:NAME, AS65000, within:10.0.0.0/8"
        value={text}
        onChange={(e) => type(e.target.value)}
        onKeyDown={key}
        spellCheck={false}
        autoCapitalize="off"
        autoComplete="off"
      />
      <Suggestions
        id={id}
        options={options}
        active={active}
        hidden={options.length === 0}
        onActive={setActive}
        onPick={pick}
      />
    </form>
  );
}
