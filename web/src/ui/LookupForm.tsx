import { useNavigate, useSearch } from "@tanstack/react-router";
import { type SubmitEvent, useId, useState } from "react";
import { fromInput, toInput } from "../lib/format";
import { answer, term } from "../lib/scope";
import { useAccess } from "../lib/session";
import { Field, Notice, SelectField, TextField } from "./base";
import { Icon } from "./Icon";
import { Popover } from "./Popover";
import { useSuggestions } from "./Suggest";

export interface Wanted {
  destination: string;
  /** A term of the search, such as table:global. */
  table: string;
  location: string;
  router: string;
}

/** The search that a person would type. */
export const write = ({ destination, table, location, router }: Wanted): string =>
  [
    table.startsWith("vrf:") ? term("vrf", table.slice("vrf:".length)) : table,
    location === "" ? "" : term("location", location),
    router === "" ? "" : term("router", router),
    destination,
  ]
    .filter(Boolean)
    .join(" ");

const GLOBAL = "Global";
const asTable = (name: string): string =>
  name === "" ? "" : name.toLowerCase() === GLOBAL.toLowerCase() ? "table:global" : `vrf:${name}`;

/** Asks for one thing at a time, for people who do not know the words of the search. */
export function LookupForm({ onClose }: { onClose?: () => void }) {
  const access = useAccess();
  const { at } = useSearch({ strict: false });
  const navigate = useNavigate();
  const [destination, setDestination] = useState("");
  const [table, setTable] = useState("");
  const [location, setLocation] = useState("");
  const [router, setRouter] = useState("");
  const [moment, setMoment] = useState(at === undefined ? "" : toInput(at));
  const [missing, setMissing] = useState(false);
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    const q = write({
      destination: destination.trim(),
      table: asTable(table.trim()),
      location: location.trim(),
      router: router.trim(),
    });
    // Without the search there is only the page of one destination.
    if (q === "" || (!access.search && destination.trim() === "")) {
      setMissing(true);
      return;
    }
    onClose?.();
    void navigate(answer(q, fromInput(moment)));
  };
  return (
    <form className="lookup" aria-label="Build a lookup" onSubmit={submit}>
      <TextField
        label="Destination"
        placeholder="Address or prefix"
        autoComplete="off"
        value={destination}
        onChange={setDestination}
      />
      {access.full ? (
        <Name
          kind="vrf"
          label="Routing table"
          first={GLOBAL}
          placeholder="Global, or a VRF"
          value={table}
          onChange={setTable}
        />
      ) : (
        <SelectField
          label="Routing table"
          value={table}
          options={[
            ["", "Any"],
            ...(access.global ? [[GLOBAL, GLOBAL] as const] : []),
            ...access.vrfs.map((v) => [v, v] as const),
          ]}
          onChange={setTable}
        />
      )}
      {access.search && (
        <>
          <Name kind="location" label="Location" placeholder="Seen from" value={location} onChange={setLocation} />
          <Name kind="router" label="Router" placeholder="Seen by" value={router} onChange={setRouter} />
        </>
      )}
      {access.history && (
        <Field label="Moment, UTC" hint="Empty for now">
          {(id, by) => (
            <input
              id={id}
              aria-describedby={by}
              type="datetime-local"
              step="1"
              value={moment}
              onChange={(e) => setMoment(e.target.value)}
            />
          )}
        </Field>
      )}
      {missing && (
        <Notice tone="warning">{access.search ? "Fill in at least one field." : "Fill in a destination."}</Notice>
      )}
      <div className="actions">
        <button type="submit" className="primary">
          Look it up
        </button>
      </div>
    </form>
  );
}

interface NameProps {
  kind: "vrf" | "location" | "router";
  label: string;
  placeholder: string;
  /** Offered before anything is typed. */
  first?: string;
  value: string;
  onChange: (v: string) => void;
}

/** A field that completes the names the server knows. */
function Name({ kind, label, placeholder, first, value, onChange }: NameProps) {
  const list = useId();
  const found = useSuggestions(`${kind}:${value}`, true).filter((o) => o.kind === kind);
  return (
    <Field label={label}>
      {(id) => (
        <>
          <input
            id={id}
            list={list}
            placeholder={placeholder}
            value={value}
            spellCheck={false}
            autoComplete="off"
            onChange={(e) => onChange(e.target.value)}
          />
          <datalist id={list}>
            {first !== undefined && <option value={first} />}
            {found.map((o) => (
              <option key={o.term} value={o.name}>
                {o.hint}
              </option>
            ))}
          </datalist>
        </>
      )}
    </Field>
  );
}

/** Opens the form beside a search box. */
export const LookupButton = ({ words = false }: { words?: boolean }) => (
  <Popover
    label="Build a lookup"
    className={words ? "" : "square"}
    look="looking"
    face={
      <>
        <Icon name="filter" />
        {words && "Build a lookup"}
      </>
    }
  >
    {(close) => <LookupForm onClose={close} />}
  </Popover>
);
