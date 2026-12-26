import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { call, client } from "../../lib/api";
import {
  apply,
  DEFAULT,
  MODES,
  type Mode,
  type Pair,
  pairs,
  type Palette,
  PRESETS,
  type Theme as Colors,
  themeQuery,
  type Token,
  TOKENS,
} from "../../lib/theme";
import { Choice, errorText, Load, Notice, Status } from "../../ui/base";
import { Icon } from "../../ui/Icon";
import { TableTag } from "../../ui/TableTag";

const NAMES: Record<Token, [name: string, use: string]> = {
  primary: ["Primary", "Buttons, links, selection"],
  accent: ["Accent", "VRFs"],
  background: ["Background", "Behind everything"],
  surface: ["Surface", "Tables, panels, menu"],
  text: ["Text", "Words and numbers"],
  good: ["Good", "Up, valid, in use"],
  warning: ["Warning", "Changed, worth a look"],
  critical: ["Critical", "Down, withdrawn, invalid"],
};

const COLOR = /^#[0-9a-f]{6}$/i;
const same = (a: Colors, b: Colors): boolean =>
  MODES.every((m) => TOKENS.every((t) => a[m][t].toLowerCase() === b[m][t].toLowerCase()));
const whole = (p: Palette): boolean => TOKENS.every((t) => COLOR.test(p[t]));
/** Somebody is typing. Until a color is whole, the one before it counts. */
const filled = (p: Palette, from: Palette): Palette =>
  Object.fromEntries(TOKENS.map((t) => [t, COLOR.test(p[t]) ? p[t] : from[t]])) as Palette;

/** The colors of the site, for everyone. */
export function Theme() {
  const theme = useQuery(themeQuery);
  return <Load of={theme}>{({ colors }) => <Form saved={colors ?? DEFAULT.colors} />}</Load>;
}

function Form({ saved }: { saved: Colors }) {
  const [draft, setDraft] = useState<Colors>();
  // What was saved when the editing began, to tell when somebody else saves.
  const [basis, setBasis] = useState(saved);
  const [mode, setMode] = useState<Mode>("light");
  const queries = useQueryClient();
  const colors = draft ?? saved;
  const save = useMutation({
    mutationFn: (to: Colors) =>
      call(client.PUT("/api/v1/theme", { body: same(to, DEFAULT.colors) ? {} : { colors: to } })),
    onSuccess: (now, sent) => {
      queries.setQueryData(themeQuery.queryKey, now);
      setBasis(sent);
      // What was changed while it was being saved is still to be saved.
      setDraft((d) => (d !== undefined && !same(d, sent) ? d : undefined));
    },
  });
  const edit = (to: Colors) => {
    if (draft === undefined) setBasis(saved);
    save.reset();
    setDraft(same(to, saved) ? undefined : to);
  };
  const shown: Colors = { light: filled(colors.light, saved.light), dark: filled(colors.dark, saved.dark) };
  const poor = (m: Mode): Pair[] => pairs(shown[m]).filter((p) => p.ratio < 4.5);
  const trouble = (m: Mode) => !whole(colors[m]) || poor(m).length > 0;
  const name = (m: Mode, text: string) => (trouble(m) && m !== mode ? `${text}, look here` : text);
  return (
    <section className="theme">
      <div className="head">
        <h2>Theme</h2>
        <p>
          Everyone sees it after you save. Each person sees the light or the dark colors, as their system does or as
          they choose.
        </p>
        <div className="actions">
          <button type="button" onClick={() => edit(DEFAULT.colors)}>
            Reset to default
          </button>
          <button
            type="button"
            disabled={draft === undefined}
            onClick={() => {
              save.reset();
              setDraft(undefined);
            }}
          >
            Cancel
          </button>
          <button
            type="button"
            className="primary"
            disabled={draft === undefined || !MODES.every((m) => whole(colors[m])) || save.isPending}
            onClick={() => save.mutate(colors)}
          >
            Save theme
          </button>
        </div>
      </div>
      {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
      {save.isSuccess && draft === undefined && <Notice tone="good">Saved. Everyone sees it now.</Notice>}
      {draft !== undefined && !same(basis, saved) && (
        <Notice tone="warning">
          Somebody else saved a theme meanwhile. Your edits are still here. Saving them replaces the other one.
        </Notice>
      )}
      <div className="presets" role="group" aria-label="Prebuilt themes">
        {PRESETS.map((p) => (
          <button key={p.id} type="button" aria-pressed={same(p.colors, colors)} onClick={() => edit(p.colors)}>
            <span className="swatches" aria-hidden="true">
              {(["primary", "accent", "background", "text"] as const).map((t) => (
                <span key={t} style={{ background: p.colors[mode][t] }} />
              ))}
            </span>
            {p.name}
          </button>
        ))}
      </div>
      <div className="theme-parts">
        <section className="panel" aria-label="Colors">
          <div className="head">
            <h3>Colors</h3>
            <Choice
              label="Colors for"
              value={mode}
              options={[
                ["light", name("light", "Light")],
                ["dark", name("dark", "Dark")],
              ]}
              onChange={setMode}
            />
          </div>
          {TOKENS.map((t) => (
            <ColorField
              key={`${mode} ${t}`}
              token={t}
              value={colors[mode][t]}
              pairs={pairs(shown[mode]).filter((p) => p.token === t)}
              onChange={(c) => edit({ ...colors, [mode]: { ...colors[mode], [t]: c } })}
            />
          ))}
        </section>
        <section className="panel" aria-label="Preview">
          <div className="head">
            <h3>Preview</h3>
            <p>Sample routes, not from your network</p>
          </div>
          <Sample colors={shown} mode={mode} />
        </section>
      </div>
    </section>
  );
}

interface ColorFieldProps {
  token: Token;
  value: string;
  /** Where this color carries text. */
  pairs: Pair[];
  onChange: (color: string) => void;
}

function ColorField({ token, value, pairs: all, onChange }: ColorFieldProps) {
  const [name, use] = NAMES[token];
  const valid = COLOR.test(value);
  const worst = all.toSorted((a, b) => a.ratio - b.ratio)[0];
  const poor = worst !== undefined && worst.ratio < 4.5;
  const id = `color-${token}`;
  return (
    <div className="color">
      <input
        type="color"
        aria-label={`Pick ${name.toLowerCase()}`}
        value={valid ? value.toLowerCase() : "#000000"}
        onChange={(e) => onChange(e.target.value)}
      />
      <div>
        <label htmlFor={id}>{name}</label>
        <p className="hint" id={`${id}-use`}>
          {use}
        </p>
      </div>
      <input
        id={id}
        className="addr"
        aria-describedby={`${id}-use`}
        aria-invalid={!valid}
        value={value}
        maxLength={7}
        spellCheck={false}
        autoComplete="off"
        onChange={(e) => onChange(e.target.value.trim())}
      />
      <span className="ratio">
        {valid && worst !== undefined && <Status tone={poor ? "warning" : "good"}>{worst.ratio.toFixed(1)} : 1</Status>}
      </span>
      {!valid && <p className="color-note">Write six digits, such as #1D4F91.</p>}
      {valid && poor && (
        <p className="color-note">
          Hard to read: {worst.name}. Text needs 4.5 : 1.{" "}
          {worst.fix !== undefined && (
            <button type="button" className="link" onClick={() => onChange(worst.fix ?? value)}>
              Use {worst.fix.toUpperCase()}
            </button>
          )}
        </p>
      )}
    </div>
  );
}

const SAMPLES = [
  {
    nlri: "192.0.2.0/25",
    family: "vpnv4",
    rd: "65000:1016",
    vrfs: ["sample-prod"],
    vrf_count: 1,
    path: "",
    changed: "2 min ago",
    recent: true,
  },
  {
    nlri: "192.0.2.128/25",
    family: "vpnv4",
    rd: "65000:7777",
    vrfs: [],
    vrf_count: 0,
    path: "65088",
    changed: "6 min ago",
    recent: true,
  },
  { nlri: "198.51.100.0/24", family: "ipv4-unicast", path: "64511 64496", changed: "2 h ago", recent: false },
];

/** A small page that wears the colors, while the page around it does not. */
function Sample({ colors, mode }: { colors: Colors; mode: Mode }) {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (box.current !== null) apply(colors, box.current);
  }, [colors]);
  return (
    <div ref={box} className="themed sample" style={{ colorScheme: mode }} inert>
      <p className="verdict">
        <span className="addr">192.0.2.0/25</span>{" "}
        <TableTag of={{ ...SAMPLES[0], family: "vpnv4", nlri: "", rd: undefined }} link={false} large />
      </p>
      <div className="table">
        <table>
          <thead>
            <tr>
              {["Destination", "Routing table", "AS path", "Changed"].map((h) => (
                <th key={h}>{h}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {SAMPLES.map((s, i) => (
              <tr key={s.nlri} className={i === 0 ? "selected" : undefined}>
                <td>
                  <strong className="addr">{s.nlri}</strong>
                </td>
                <td>
                  <TableTag of={s} link={false} />
                </td>
                <td className={s.path === "" ? "quiet" : "addr"}>{s.path || "Inside your AS"}</td>
                <td>
                  <span className={s.recent ? "recent" : undefined}>
                    {s.recent && <Icon name="changes" />}
                    {s.changed}
                  </span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="notice warning">A warning looks like this</div>
      <div className="sample-row">
        <Status tone="good">Session up</Status>
        <Status tone="warning">Changed</Status>
        <Status tone="critical">Withdrawn</Status>
      </div>
      <div className="sample-row">
        <button type="button" className="primary">
          Look it up
        </button>
        <button type="button">Cancel</button>
        <span className="sample-link">A link</span>
      </div>
    </div>
  );
}
