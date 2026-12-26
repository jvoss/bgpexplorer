import { useNavigate, useSearch } from "@tanstack/react-router";
import { type KeyboardEvent, type SubmitEvent, useEffect, useEffectEvent, useId, useRef, useState } from "react";
import type { Suggestion } from "../lib/api";
import { answer, wordAt } from "../lib/scope";
import { Icon } from "./Icon";
import { stepTo, Suggestions, useSuggestions } from "./Suggest";

/** Whether a key belongs to what somebody is doing: typing, choosing, or answering a dialog. */
const busy = (at: EventTarget | null): boolean =>
  document.querySelector("dialog[open]") !== null ||
  (at instanceof HTMLElement &&
    (at.isContentEditable ||
      at.closest("input:not([type=checkbox], [type=radio]), textarea, select, [role=menu]") !== null));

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
  const form = useRef<HTMLFormElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const id = useId();

  const word = wordAt(text, cursor);
  const options = useSuggestions(word, open);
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
      else setActive(stepTo(active, step, options.length));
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
      <Suggestions id={id} options={options} active={active} hidden={!listed} onActive={setActive} onPick={pick} />
    </form>
  );
}
