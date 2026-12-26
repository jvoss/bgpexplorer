import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { type KeyboardEvent, type SubmitEvent, useEffect, useEffectEvent, useId, useRef, useState } from "react";
import { call, client, query, type Suggestion } from "../lib/api";
import { answer, wordAt } from "../lib/scope";
import { useAccess } from "../lib/session";
import { Icon } from "./Icon";

const KINDS: Record<Suggestion["kind"], string> = {
  key: "Search by",
  table: "Tables",
  family: "Address families",
  vrf: "VRFs",
  location: "Locations",
  router: "Routers",
  as: "Networks",
};

function useSettled(value: string, delay: number): string {
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    const id = setTimeout(() => setSettled(value), delay);
    return () => clearTimeout(id);
  }, [value, delay]);
  return settled;
}

/** Whether a key belongs to what somebody is doing: typing, choosing, or answering a dialog. */
const busy = (at: EventTarget | null): boolean =>
  document.querySelector("dialog[open]") !== null ||
  (at instanceof HTMLElement && (at.isContentEditable || at.closest("input, textarea, select, [role=menu]") !== null));

interface SearchBoxProps {
  initial?: string;
  /** The box of the page itself, not the one in the top bar. */
  large?: boolean;
}

/**
 * Search for anything. Keys such as vrf: and location: narrow it, and complete
 * while typing, so that nobody has to scroll through hundreds of names.
 */
export function SearchBox({ initial = "", large = false }: SearchBoxProps) {
  const [text, setText] = useState(initial);
  const [cursor, setCursor] = useState(initial.length);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const navigate = useNavigate();
  const { at } = useSearch({ strict: false });
  const { full } = useAccess();
  const form = useRef<HTMLFormElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const id = useId();

  const word = wordAt(text, cursor);
  const asked = useSettled(word, 120);
  const found = useQuery({
    queryKey: ["suggest", asked],
    queryFn: () => call(client.GET("/api/v1/search/suggestions", { params: { query: query({ q: asked }) } })),
    placeholderData: keepPreviousData,
    enabled: open && full,
    staleTime: 60_000,
  });
  const options = (found.data?.items ?? []).filter((o) => o.term !== word);
  const listed = open && options.length > 0;

  const leave = useEffectEvent((e: Event) => {
    if (e.target instanceof Node && form.current?.contains(e.target) === false) setOpen(false);
  });
  const focus = useEffectEvent((e: globalThis.KeyboardEvent) => {
    const slash = e.key === "/" && !(e.metaKey || e.ctrlKey || e.altKey) && !busy(e.target);
    if (!slash && (e.key.toLowerCase() !== "k" || !(e.metaKey || e.ctrlKey))) return;
    e.preventDefault();
    input.current?.focus();
    input.current?.select();
  });
  useEffect(() => {
    document.addEventListener("keydown", focus);
    document.addEventListener("pointerdown", leave);
    document.addEventListener("focusin", leave);
    return () => {
      document.removeEventListener("keydown", focus);
      document.removeEventListener("pointerdown", leave);
      document.removeEventListener("focusin", leave);
    };
  }, []);

  const type = (value: string, place: number) => {
    setText(value);
    setCursor(place);
    setActive(-1);
    setOpen(true);
  };
  const pick = (o: Suggestion) => {
    const before = text.slice(0, cursor - word.length);
    const added = o.term.endsWith(":") ? o.term : `${o.term} `;
    type(before + added + text.slice(cursor).trimStart(), before.length + added.length);
    input.current?.focus();
  };
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    if (text.trim() === "") return;
    setOpen(false);
    void navigate(answer(text, at));
  };
  const key = (e: KeyboardEvent<HTMLInputElement>) => {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    const chosen = listed ? options[active] : undefined;
    if (step !== undefined) {
      if (!listed) setOpen(true);
      else setActive(((active + 1 + step + options.length + 1) % (options.length + 1)) - 1);
    } else if (e.key === "Escape" && listed) setOpen(false);
    else if ((e.key === "Enter" || e.key === "Tab") && chosen !== undefined) pick(chosen);
    else return;
    e.preventDefault();
  };
  return (
    <form ref={form} className={large ? "search large" : "search"} role="search" onSubmit={submit}>
      <input
        ref={input}
        type="search"
        role="combobox"
        aria-label="Search routes"
        aria-expanded={listed}
        aria-controls={id}
        aria-autocomplete="list"
        aria-activedescendant={listed && active >= 0 ? `${id}-${active}` : undefined}
        aria-keyshortcuts="/ Meta+K Control+K"
        placeholder={large ? "Address, prefix, AS number or VRF" : "Search routes"}
        value={text}
        onChange={(e) => type(e.target.value, e.target.selectionStart ?? e.target.value.length)}
        onSelect={(e) => setCursor(e.currentTarget.selectionStart ?? 0)}
        onPointerDown={() => setOpen(true)}
        onKeyDown={key}
        spellCheck={false}
        autoCapitalize="off"
        autoComplete="off"
      />
      <kbd aria-hidden="true">/</kbd>
      <button type="submit" className={large ? "primary" : "quiet"} aria-label="Search">
        <Icon name="search" />
        <span>Search</span>
      </button>
      <div id={id} className="suggestions" role="listbox" aria-label="Suggestions" hidden={!listed}>
        {options.map((o, i) => (
          <div key={o.term} role="presentation">
            {o.kind !== options[i - 1]?.kind && <p role="presentation">{KINDS[o.kind]}</p>}
            <button
              id={`${id}-${i}`}
              type="button"
              role="option"
              tabIndex={-1}
              aria-selected={i === active}
              onPointerEnter={() => setActive(i)}
              onClick={() => pick(o)}
            >
              <span>{o.name}</span>
              <span className="hint">{o.hint}</span>
            </button>
          </div>
        ))}
      </div>
    </form>
  );
}
