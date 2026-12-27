import { ACCESS } from "./People";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useId, useState } from "react";
import { type AccessRule, type AccessRuleInput, call, client, query } from "../../lib/api";
import { plural } from "../../lib/format";
import {
  Confirm,
  Dialog,
  Empty,
  errorText,
  Field,
  Load,
  Notice,
  SelectField,
  Status,
  Table,
  TextField,
} from "../../ui/base";

type Role = AccessRule["role"];

const ROLES: readonly (readonly [Role, string])[] = [
  ["limited", "Limited, sees only what you pick below"],
  ["viewer", "Viewer, can look at everything"],
  ["operator", "Operator, can also edit VRFs, rules and anomalies"],
  ["admin", "Administrator, can also manage access"],
];

const EMPTY: AccessRuleInput = {
  name: "",
  enabled: true,
  guests: false,
  groups: [],
  role: "limited",
  global: true,
  private: false,
  ranges: [],
  vrfs: [],
  search: true,
  history: false,
  communities: false,
};

/** Says in a few words what a rule opens. */
export function opens(r: AccessRuleInput): string {
  if (r.role !== "limited") return "Everything a role with this name can do";
  const what: string[] = [];
  if (r.global) {
    const where = r.ranges.length === 0 ? "Global table" : `${plural(r.ranges.length, "range")} of the global table`;
    what.push(r.private ? `${where}, with private addresses` : where);
  }
  if (r.vrfs.length > 0) what.push(plural(r.vrfs.length, "VRF"));
  const how = [
    r.search ? "search" : "look up one address",
    r.history ? "history" : "",
    r.communities ? "community meanings" : "",
  ]
    .filter(Boolean)
    .join(", ");
  return `${what.join(" and ")}: ${how}`;
}

function VRFName({ id }: { id: number }) {
  const vrf = useQuery({
    queryKey: ["vrf-name", id],
    queryFn: () => call(client.GET("/api/v1/vrfs/{id}", { params: { path: { id } } })),
    staleTime: 60_000,
  });
  return <>{vrf.data?.vrf.name ?? (vrf.error === null ? "Loading" : "Deleted VRF")}</>;
}

/** Picks VRFs by typing a part of the name, because there can be thousands. */
function VRFPicker({ value, onChange }: { value: number[]; onChange: (v: number[]) => void }) {
  const [text, setText] = useState("");
  const wanted = text.trim();
  const found = useQuery({
    queryKey: ["vrfs", "pick", wanted],
    queryFn: () => call(client.GET("/api/v1/vrfs", { params: { query: query({ q: wanted, limit: 8 }) } })),
    enabled: wanted !== "",
  });
  const options = (found.data?.items ?? []).filter((v) => !value.includes(v.id));
  return (
    <div className="field">
      <TextField
        label="VRFs"
        value={text}
        onChange={setText}
        autoComplete="off"
        placeholder="Name, customer or route target"
        hint="They see the routes that these VRFs import, and no other VPN"
      />
      {options.length > 0 && (
        <ul className="tags">
          {options.map((v) => (
            <li key={v.id}>
              <button
                type="button"
                onClick={() => {
                  onChange([...value, v.id]);
                  setText("");
                }}
              >
                Add {v.name}
              </button>
            </li>
          ))}
        </ul>
      )}
      {wanted !== "" && found.data !== undefined && options.length === 0 && (
        <p className="hint">No other VRF matches.</p>
      )}
      {value.length > 0 && (
        <ul className="tags" aria-label="Chosen VRFs">
          {value.map((id) => (
            <li key={id}>
              <VRFName id={id} />
              <button type="button" className="link" onClick={() => onChange(value.filter((v) => v !== id))}>
                Remove<span className="sr"> VRF {id}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

function Lines({
  label,
  hint,
  value,
  onChange,
}: {
  label: string;
  hint: string;
  value: string;
  onChange: (v: string) => void;
}) {
  return (
    <Field label={label} hint={hint}>
      {(id, by) => (
        <textarea
          id={id}
          aria-describedby={by}
          rows={3}
          value={value}
          spellCheck={false}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </Field>
  );
}

const split = (text: string, by: RegExp): string[] =>
  text
    .split(by)
    .map((t) => t.trim())
    .filter(Boolean);

interface RuleFormProps {
  rule: AccessRule | undefined;
  /** Starts a new rule with this group. */
  group?: string;
  onClose: () => void;
}

export function RuleForm({ rule, group, onClose }: RuleFormProps) {
  const [v, setV] = useState<AccessRuleInput>(rule ?? { ...EMPTY, name: group ?? "" });
  const [groups, setGroups] = useState((rule?.groups ?? (group === undefined ? [] : [group])).join("\n"));
  const [ranges, setRanges] = useState((rule?.ranges ?? []).join("\n"));
  const who = useId();
  const queries = useQueryClient();
  const known = useQuery({
    queryKey: ["people", "groups", "seen"],
    queryFn: () => call(client.GET("/api/v1/groups", { params: { query: { limit: 200 } } })),
  });
  const change = (part: Partial<AccessRuleInput>) => setV((old) => ({ ...old, ...part }));
  const save = useMutation({
    mutationFn: () => {
      const body: AccessRuleInput = {
        name: v.name,
        enabled: v.enabled,
        guests: v.guests,
        groups: v.guests ? [] : split(groups, /\n/),
        role: v.guests ? "limited" : v.role,
        global: v.global,
        private: v.private,
        ranges: split(ranges, /[\s,]+/),
        vrfs: v.vrfs,
        search: v.search,
        history: v.history,
        communities: v.communities ?? false,
      };
      return rule === undefined
        ? call(client.POST("/api/v1/access-rules", { body }))
        : call(client.PUT("/api/v1/access-rules/{id}", { params: { path: { id: rule.id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries({ queryKey: ["access-rules"] });
      await queries.invalidateQueries({ queryKey: ["people"] });
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  const check = (key: "global" | "private" | "search" | "history" | "communities" | "enabled", text: string) => (
    <label className="check">
      <input type="checkbox" checked={v[key]} onChange={(e) => change({ [key]: e.target.checked })} />
      {text}
    </label>
  );
  const taken = new Set(split(groups, /\n/));
  const more = (known.data?.items ?? [])
    .map((g) => g.name)
    .filter((g) => !taken.has(g))
    .slice(0, 12);
  return (
    <Dialog title={rule === undefined ? "Add access rule" : `Edit ${rule.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={v.name} onChange={(name) => change({ name })} required />
        <fieldset className="stack">
          <legend>Applies to</legend>
          <label className="check">
            <input type="radio" name={who} checked={v.guests} onChange={() => change({ guests: true })} />
            Guests, who did not sign in
          </label>
          <label className="check">
            <input type="radio" name={who} checked={!v.guests} onChange={() => change({ guests: false })} />
            Groups from single sign-on
          </label>
        </fieldset>
        {!v.guests && (
          <>
            <Lines
              label="Groups"
              hint="One on each line, written as your identity provider sends it. * means everyone who signs in there"
              value={groups}
              onChange={setGroups}
            />
            {more.length > 0 && (
              <ul className="tags" aria-label="Groups seen so far">
                {more.map((g) => (
                  <li key={g}>
                    <button type="button" onClick={() => setGroups([...taken, g].join("\n"))}>
                      Add {g}
                    </button>
                  </li>
                ))}
              </ul>
            )}
            <SelectField label="Access" value={v.role} options={ROLES} onChange={(role) => change({ role })} />
          </>
        )}
        {(v.guests || v.role === "limited") && (
          <>
            <fieldset className="stack">
              <legend>What they see</legend>
              {check("global", "The global table")}
              {v.global && check("private", "Private and reserved addresses in the global table")}
            </fieldset>
            {v.global && (
              <Lines
                label="Only these ranges of the global table"
                hint="One prefix on each line. Leave empty for all addresses"
                value={ranges}
                onChange={setRanges}
              />
            )}
            {v.guests && (
              <p className="hint">
                They also see the VRFs that are open to guests on the VRFs page, within the same limits.
              </p>
            )}
            <VRFPicker value={v.vrfs} onChange={(vrfs) => change({ vrfs })} />
            <fieldset className="stack">
              <legend>What they can do</legend>
              <p className="hint">Looking up one address always works.</p>
              {check("search", "Search and browse routes")}
              {check("history", "See changes and go back in time")}
              {check("communities", "Read what communities mean, in the words of your own list")}
            </fieldset>
            <p className="hint">
              For these routes they see the names, addresses and locations of your routers, and every BGP attribute.
            </p>
          </>
        )}
        {check("enabled", "Rule is on")}
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            {rule === undefined ? "Add rule" : "Save changes"}
          </button>
        </div>
      </form>
    </Dialog>
  );
}

export function AccessRules() {
  const [form, setForm] = useState<"new" | AccessRule>();
  const [removing, setRemoving] = useState<AccessRule>();
  const queries = useQueryClient();
  const rules = useQuery({ queryKey: ["access-rules"], queryFn: () => call(client.GET("/api/v1/access-rules")) });
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/access-rules/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries({ queryKey: ["access-rules"] });
      await queries.invalidateQueries({ queryKey: ["people"] });
    },
  });
  return (
    <section>
      <div className="head">
        <h2>Access rules</h2>
        <p>Open something to people without an account, or give access by single sign-on group.</p>
        <button type="button" onClick={() => setForm("new")}>
          Add access rule
        </button>
      </div>
      {form !== undefined && <RuleForm rule={form === "new" ? undefined : form} onClose={() => setForm(undefined)} />}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete rule"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          Whoever has access only through this rule loses it at once.
        </Confirm>
      )}
      <Load of={rules}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="Only people with an account can sign in">
              <p>Add a rule to open a public view, or to let groups in.</p>
            </Empty>
          ) : (
            <Table
              label="Access rules"
              rows={l.items}
              id={(r) => r.id}
              find={(r) => `${r.name} ${r.guests ? "guests" : r.groups.join(" ")} ${r.role}`}
              columns={[
                { head: "Name", cell: (r) => r.name },
                {
                  head: "Applies to",
                  wide: true,
                  cell: (r) =>
                    r.guests
                      ? "Guests"
                      : r.groups.slice(0, 4).join(", ") +
                        (r.groups.length > 4 ? ` and ${r.groups.length - 4} more` : ""),
                },
                { head: "Access", cell: (r) => ACCESS[r.role] },
                { head: "Opens", wide: true, cell: opens },
                {
                  head: "State",
                  cell: (r) => (r.enabled ? <Status tone="good">On</Status> : <Status tone="neutral">Off</Status>),
                },
                {
                  head: "Actions",
                  cell: (r) => (
                    <span className="actions start">
                      <button type="button" className="link" onClick={() => setForm(r)}>
                        Edit
                      </button>
                      <button type="button" className="link" onClick={() => setRemoving(r)}>
                        Delete
                      </button>
                    </span>
                  ),
                },
              ]}
            />
          )
        }
      </Load>
      {(rules.data?.items.length ?? 0) > 1 && (
        <p className="hint">
          The highest role wins when several rules match. Between limited rules, the first in this list counts.
        </p>
      )}
    </section>
  );
}
