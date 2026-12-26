import { useNavigate } from "@tanstack/react-router";
import { type SubmitEvent, useEffect, useState } from "react";
import { without } from "../lib/api";
import { ago, fromInput, stamp, toInput } from "../lib/format";
import { neighbors, useMoments } from "../lib/moments";
import { Field, Notice } from "./base";
import { Icon } from "./Icon";
import { Menu } from "./Menu";

function useGo() {
  const navigate = useNavigate();
  return (t: string | undefined) =>
    void navigate({
      to: ".",
      search: (s) => (t === undefined ? without(s, "at") : { ...s, at: t }),
      resetScroll: false,
    });
}

const before = (ms: number, of = Date.now()) => new Date(of - ms).toISOString();

function Exact({ at, go }: { at: string | undefined; go: (t: string) => void }) {
  const [start] = useState(() => toInput(at ?? before(3_600_000)));
  const [refused, setRefused] = useState(false);
  const submit = (e: SubmitEvent<HTMLFormElement>) => {
    e.preventDefault();
    const v = new FormData(e.currentTarget).get("time");
    const t = typeof v === "string" ? fromInput(v) : undefined;
    if (t === undefined || new Date(t).getTime() > Date.now()) setRefused(true);
    else go(t);
  };
  return (
    <form className="exact" onSubmit={submit} noValidate>
      <Field label="Exact time, UTC">
        {(id) => <input id={id} type="datetime-local" name="time" step="1" defaultValue={start} />}
      </Field>
      <button type="submit" className="primary">
        Go
      </button>
      {refused && <Notice tone="critical">Pick a time in the past.</Notice>}
    </form>
  );
}

/** Moves the page to another moment. */
export function TimeControl({ at }: { at: string | undefined }) {
  const go = useGo();
  const [last] = useMoments();
  const label = at === undefined ? "Go back in time" : "Another time";
  return (
    <div className="time">
      <Menu
        label={label}
        face={
          <>
            <Icon name="clock" />
            <span>{label}</span>
          </>
        }
        items={[
          { name: "10 minutes ago", act: () => go(before(600_000)) },
          { name: "1 hour ago", act: () => go(before(3_600_000)) },
          { name: "Yesterday, same time", act: () => go(before(86_400_000)) },
          ...(last === undefined
            ? []
            : [{ name: "Before the last change", act: () => go(before(1_000, new Date(last.time).getTime())) }]),
        ]}
      >
        {(close) => (
          <Exact
            at={at}
            go={(t) => {
              close();
              go(t);
            }}
          />
        )}
      </Menu>
    </div>
  );
}

/** Says that the page shows the past, for as long as it does. */
export function PastStrip({ at, steps }: { at: string; steps: boolean }) {
  const go = useGo();
  const { earlier, later } = neighbors(useMoments(), new Date(at).getTime());
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(id);
  }, []);
  return (
    <div className="past" role="group" aria-label="The past">
      <p role="status">
        <Icon name="clock" />
        <strong>{stamp(at)}</strong> <span>{ago(at, now)}</span>
      </p>
      <div className="actions">
        {steps && (
          <>
            <button type="button" disabled={earlier === undefined} onClick={() => go(earlier)}>
              Earlier change
            </button>
            <button type="button" disabled={later === undefined} onClick={() => go(later)}>
              Later change
            </button>
          </>
        )}
        <button type="button" className="primary" onClick={() => go(undefined)}>
          Return to live
        </button>
      </div>
    </div>
  );
}
