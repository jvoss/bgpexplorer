import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { call, client, query, type Suggestion } from "../lib/api";
import { useAccess } from "../lib/session";
import { useSettled } from "../lib/settled";
import { KEYS } from "../lib/terms";

const KINDS: Record<Suggestion["kind"], string> = {
  key: "Search by",
  table: "Tables",
  family: "Address families",
  vrf: "VRFs",
  location: "Locations",
  router: "Routers",
  as: "Networks",
};

/** What could complete a word. Only people who may see every name get names. */
export function useSuggestions(word: string, on: boolean): Suggestion[] {
  const { full } = useAccess();
  const asked = useSettled(word, 120);
  const found = useQuery({
    queryKey: ["suggest", asked],
    queryFn: () => call(client.GET("/api/v1/search/suggestions", { params: { query: query({ q: asked }) } })),
    placeholderData: keepPreviousData,
    enabled: on && full,
    staleTime: 60_000,
  });
  if (!on) return [];
  return (full ? (found.data?.items ?? []) : KEYS.filter((k) => k.term.startsWith(word.toLowerCase()))).filter(
    (o) => o.term !== word,
  );
}

/** Names of routers or locations that contain a text, for a field with choices. */
export function useNames(kind: "router" | "location", text: string): string[] {
  const { full } = useAccess();
  const asked = useSettled(text.trim(), 120);
  const found = useQuery({
    queryKey: ["suggest", kind, asked],
    queryFn: () =>
      call(client.GET("/api/v1/search/suggestions", { params: { query: { q: `${kind}:${asked}`, limit: 50 } } })),
    placeholderData: keepPreviousData,
    enabled: full,
    staleTime: 60_000,
  });
  return (found.data?.items ?? []).filter((o) => o.kind === kind).map((o) => o.name);
}

/** The next choice when an arrow key is pressed. Before the first one, nothing is chosen. */
export const stepTo = (active: number, step: number, length: number): number =>
  ((active + 1 + step + length + 1) % (length + 1)) - 1;

interface SuggestionsProps {
  id: string;
  options: Suggestion[];
  active: number;
  hidden: boolean;
  onActive: (i: number) => void;
  onPick: (o: Suggestion) => void;
}

export function Suggestions({ id, options, active, hidden, onActive, onPick }: SuggestionsProps) {
  return (
    <div id={id} className="suggestions" role="listbox" aria-label="Suggestions" hidden={hidden}>
      {options.map((o, i) => (
        <div key={o.term} role="presentation">
          {o.kind !== options[i - 1]?.kind && <p role="presentation">{KINDS[o.kind]}</p>}
          <button
            id={`${id}-${i}`}
            type="button"
            role="option"
            tabIndex={-1}
            aria-selected={i === active}
            onPointerEnter={() => onActive(i)}
            onClick={() => onPick(o)}
          >
            <span>{o.name}</span>
            <span className="hint">{o.hint}</span>
          </button>
        </div>
      ))}
    </div>
  );
}
