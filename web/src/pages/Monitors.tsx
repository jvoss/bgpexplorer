import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { call, client, type Monitor, type MonitorConfig, type MonitorInput } from "../lib/api";
import { ago, count, plural } from "../lib/format";
import { monitorsQuery, sourcesQuery } from "../lib/queries";
import { useCan } from "../lib/session";
import { Confirm, Dialog, Empty, errorText, Load, Notice, SelectField, Status, Table, TextField } from "../ui/base";
import { SEVERITY } from "./Anomalies";

type Kind = Monitor["kind"];
type Metric = NonNullable<MonitorConfig["metric"]>;
type Per = NonNullable<MonitorConfig["per"]>;

export const MONITOR_KINDS: Record<Kind, string> = {
  threshold: "A number crosses a limit",
  change: "Routes change",
  expect: "Routes are not as they should be",
  public: "My prefixes on the public internet",
};
const METRICS: Record<Metric, string> = {
  routes: "Routes",
  destinations: "Destinations",
  routers: "Routers that have a route",
  updates: "Updates a minute",
  origins: "Origin ASes",
  as_paths: "Different AS paths",
  next_hops: "Next hops",
  path_length: "Average AS path length",
};
const PER: Record<Per, string> = {
  router: "Each router",
  peer: "Each peer",
  rd: "Each route distinguisher",
  all: "All together",
};
const ATTRIBUTES: Record<string, string> = {
  as_path: "AS path",
  origin_as: "Origin AS",
  next_hop: "Next hop",
  local_pref: "Local preference",
  med: "MED",
  origin: "Origin code",
  communities: "Communities",
  route_targets: "Route targets",
  labels: "Labels",
  presence: "Route appears or disappears",
};

/** Says in a few words what a monitor looks for. */
export function describe({ kind, config: c }: Pick<Monitor, "kind" | "config">): string {
  const of = c.query === undefined || c.query === "" ? "" : ` of ${c.query}`;
  switch (kind) {
    case "threshold": {
      const limits = [
        c.below !== undefined ? `below ${c.below}` : "",
        c.above !== undefined ? `above ${c.above}` : "",
        c.drops_percent ? `down ${c.drops_percent}% in ${c.window_minutes ?? 0} min` : "",
        c.rises_percent ? `up ${c.rises_percent}% in ${c.window_minutes ?? 0} min` : "",
      ].filter(Boolean);
      const lasts = c.for_minutes ? ` for ${c.for_minutes} min` : "";
      return `${METRICS[c.metric ?? "routes"]}${of}, ${PER[c.per ?? "all"].toLowerCase()}: ${limits.join(" or ")}${lasts}`;
    }
    case "change":
      return `${(c.attributes ?? []).map((a) => ATTRIBUTES[a] ?? a).join(", ")}${of}${c.min_routers ? `, on ${c.min_routers} routers or more` : ""}`;
    case "expect":
      return `${c.query ?? ""} must match ${c.must ?? ""}`;
    case "public":
      return [
        c.networks?.length
          ? `${c.prefixes?.length ? c.prefixes.join(", ") : "every prefix"} of ${c.networks.map((n) => `AS${n}`).join(", ")}`
          : (c.prefixes ?? []).join(", "),
        c.origins?.length ? `only from ${c.origins.map((n) => `AS${n}`).join(", ")}` : "",
        c.upstreams?.length ? `only through ${c.upstreams.map((n) => `AS${n}`).join(", ")}` : "",
        c.min_visibility ? `seen by ${c.min_visibility}% or more` : "",
      ]
        .filter(Boolean)
        .join(", ");
  }
}

/** Starting points for what people ask for most. */
const TEMPLATES: { title: string; help: string; input: Omit<MonitorInput, "enabled"> }[] = [
  {
    title: "My prefixes appear or disappear",
    help: "The internet starts or stops seeing what your AS announces, all of it or the prefixes you name",
    input: {
      name: "My prefixes on the internet",
      kind: "public",
      severity: "critical",
      config: { min_visibility: 50, min_vantage_points: 3 },
    },
  },
  {
    title: "A peer loses routes",
    help: "The number of routes of any peer falls by a fifth within ten minutes",
    input: {
      name: "Peer loses routes",
      kind: "threshold",
      severity: "critical",
      config: { metric: "routes", per: "peer", drops_percent: 20, window_minutes: 10 },
    },
  },
  {
    title: "A path changes",
    help: "The AS path or origin of routes you choose is not what it was",
    input: {
      name: "Path change",
      kind: "change",
      severity: "warning",
      config: { query: "", attributes: ["as_path", "origin_as", "presence"] },
    },
  },
  {
    title: "Hijack or leak of my prefixes",
    help: "Someone else announces them, or they leave through the wrong upstream, anywhere in the world",
    input: { name: "My public prefixes", kind: "public", severity: "critical", config: { min_vantage_points: 3 } },
  },
  {
    title: "A route becomes hard to reach",
    help: "Fewer routers than usual have a route to a destination",
    input: {
      name: "Reachability",
      kind: "threshold",
      severity: "critical",
      config: { query: "", metric: "routers", per: "all", below: 1 },
    },
  },
  {
    title: "Wrong attributes",
    help: "Routes lack a community, or have an origin or next hop they should not have",
    input: { name: "Policy check", kind: "expect", severity: "warning", config: { query: "", must: "" } },
  },
  {
    title: "Too many updates",
    help: "A router sends far more changes than it should",
    input: {
      name: "Update rate",
      kind: "threshold",
      severity: "warning",
      config: { metric: "updates", per: "router", above: 1000, for_minutes: 5 },
    },
  },
];

const text = (v: number | undefined) => (v === undefined || v === 0 ? "" : String(v));
const words = (v: string) => v.split(/[\s,]+/).filter(Boolean);
const numbers = (v: string) => words(v).map((x) => Number(x.replace(/^as/i, "")));

/** Keeps every field as text while it is edited. */
function useFields(c: MonitorConfig) {
  const [f, setF] = useState({
    query: c.query ?? "",
    metric: c.metric ?? "routes",
    per: c.per ?? "router",
    below: c.below === undefined ? "" : String(c.below),
    above: c.above === undefined ? "" : String(c.above),
    drops: text(c.drops_percent),
    rises: text(c.rises_percent),
    window: text(c.window_minutes) || "10",
    lasts: text(c.for_minutes),
    attributes: c.attributes ?? ["as_path"],
    minRouters: text(c.min_routers),
    must: c.must ?? "",
    prefixes: (c.prefixes ?? []).join(" "),
    networks: (c.networks ?? []).join(" "),
    origins: (c.origins ?? []).join(" "),
    upstreams: (c.upstreams ?? []).join(" "),
    points: text(c.min_vantage_points),
    visibility: text(c.min_visibility),
  });
  type Fields = typeof f;
  return [
    f,
    <K extends keyof Fields>(k: K) =>
      (v: Fields[K]) =>
        setF((x) => ({ ...x, [k]: v })),
  ] as const;
}
type Fields = ReturnType<typeof useFields>[0];

const some = <K extends string>(k: K, v: string): Partial<Record<K, number>> =>
  v === "" ? {} : ({ [k]: Number(v) } as Record<K, number>);

function toConfig(kind: Kind, f: Fields): MonitorConfig {
  switch (kind) {
    case "threshold":
      return {
        query: f.query,
        metric: f.metric,
        per: f.per,
        ...some("below", f.below),
        ...some("above", f.above),
        ...some("drops_percent", f.drops),
        ...some("rises_percent", f.rises),
        ...((f.drops !== "" || f.rises !== "") && some("window_minutes", f.window)),
        ...some("for_minutes", f.lasts),
      };
    case "change":
      return { query: f.query, attributes: f.attributes, ...some("min_routers", f.minRouters) };
    case "expect":
      return { query: f.query, must: f.must };
    case "public":
      return {
        prefixes: words(f.prefixes),
        networks: numbers(f.networks),
        origins: numbers(f.origins),
        upstreams: numbers(f.upstreams),
        ...some("min_vantage_points", f.points),
        ...some("min_visibility", f.visibility),
      };
  }
}

function Now({ fields }: { fields: Fields }) {
  const { query, metric, per } = fields;
  const measure = useMutation({
    mutationFn: () => call(client.POST("/api/v1/monitors/measure", { body: { query, metric, per } })),
  });
  const list = measure.data?.items ?? [];
  const high = list[0];
  const low = list.at(-1);
  return (
    <div className="try">
      <button type="button" disabled={measure.isPending} onClick={() => measure.mutate()}>
        Measure now
      </button>
      {measure.error !== null && <Notice tone="critical">{errorText(measure.error)}</Notice>}
      {measure.isSuccess && (
        <p className="hint">
          {list.length === 0 || low === undefined
            ? "Nothing matches now."
            : list.length === 1
              ? `${low.subject === "" ? "All together" : low.subject}: ${count(Math.round(low.value))}`
              : `From ${count(Math.round(low.value))} (${low.subject === "" ? "none" : low.subject}) to ${count(Math.round(high?.value ?? 0))} (${high === undefined || high.subject === "" ? "none" : high.subject}) across ${count(list.length)}`}
        </p>
      )}
    </div>
  );
}

function MonitorForm({ of, onClose }: { of: Monitor | Omit<MonitorInput, "enabled">; onClose: () => void }) {
  const old = "id" in of ? of : undefined;
  const [name, setName] = useState(of.name);
  const [kind, setKind] = useState<Kind>(of.kind);
  const [severity, setSeverity] = useState(of.severity);
  const [f, set] = useFields(of.config);
  const sources = useQuery(sourcesQuery);
  const on = sources.data?.policy.enabled;
  const off = [
    ["ris-live", "RIS Live"],
    ["ripestat", "RIPEstat"],
  ].flatMap(([id, title]) => (on === undefined || on.includes(id ?? "") ? [] : [title]));
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const body = { name, kind, severity, enabled: old?.enabled ?? true, config: toConfig(kind, f) };
      return old === undefined
        ? call(client.POST("/api/v1/monitors", { body }))
        : call(client.PUT("/api/v1/monitors/{id}", { params: { path: { id: old.id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries({ queryKey: ["monitors"] });
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  const routes = (required: boolean) => (
    <TextField
      label="Routes"
      value={f.query}
      onChange={set("query")}
      required={required}
      placeholder="within:203.0.113.0/24"
      hint={`The same terms as the search field, like origin:65000, router:edge1 or vrf:blue.${required ? "" : " Empty means all"}`}
    />
  );
  return (
    <Dialog title={old === undefined ? "Add monitor" : `Edit ${old.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} required />
        <SelectField
          label="Tell me when"
          value={kind}
          options={Object.entries(MONITOR_KINDS) as [Kind, string][]}
          onChange={setKind}
        />
        {kind === "threshold" && (
          <>
            <SelectField
              label="Measure"
              value={f.metric}
              options={Object.entries(METRICS) as [Metric, string][]}
              onChange={set("metric")}
            />
            <SelectField
              label="For"
              value={f.per}
              options={Object.entries(PER) as [Per, string][]}
              onChange={set("per")}
            />
            {routes(false)}
            <Now fields={f} />
            <div className="pair">
              <TextField label="Lower than" type="number" value={f.below} onChange={set("below")} />
              <TextField label="Higher than" type="number" value={f.above} onChange={set("above")} />
              <TextField label="Drops by %" type="number" value={f.drops} onChange={set("drops")} />
              <TextField label="Rises by %" type="number" value={f.rises} onChange={set("rises")} />
              <TextField label="Within minutes" type="number" value={f.window} onChange={set("window")} />
              <TextField label="Lasts minutes" type="number" value={f.lasts} onChange={set("lasts")} placeholder="0" />
            </div>
          </>
        )}
        {kind === "change" && (
          <>
            {routes(true)}
            <fieldset className="kinds">
              <legend>What changes</legend>
              {Object.entries(ATTRIBUTES).map(([k, v]) => (
                <label key={k} className="check">
                  <input
                    type="checkbox"
                    checked={f.attributes.includes(k)}
                    onChange={() =>
                      set("attributes")(
                        f.attributes.includes(k) ? f.attributes.filter((x) => x !== k) : [...f.attributes, k],
                      )
                    }
                  />{" "}
                  {v}
                </label>
              ))}
            </fieldset>
            <TextField
              label="On at least this many routers"
              type="number"
              value={f.minRouters}
              onChange={set("minRouters")}
              placeholder="1"
            />
          </>
        )}
        {kind === "expect" && (
          <>
            {routes(true)}
            <TextField
              label="Must match"
              value={f.must}
              onChange={set("must")}
              required
              placeholder="origin:65000 community:65000:100"
              hint="Every route above has to match all of these terms"
            />
          </>
        )}
        {kind === "public" && (
          <>
            {off.length > 0 && (
              <Notice tone="warning">
                {off.join(" and ")} {off.length > 1 ? "are" : "is"} off. RIPEstat says what is there, and RIS Live tells
                of changes at once. An administrator can turn them on under Outside sources.
              </Notice>
            )}
            <TextField
              label="My AS numbers"
              value={f.networks}
              onChange={set("networks")}
              required={f.prefixes.trim() === ""}
              placeholder="65000"
              hint="Tells you when the internet sees a new prefix from them"
            />
            <TextField
              label="My prefixes"
              value={f.prefixes}
              onChange={set("prefixes")}
              required={f.networks.trim() === ""}
              placeholder="198.51.100.0/22 2001:db8::/32"
              hint="Empty means all that these AS numbers announce. Name prefixes or whole ranges to watch only those"
            />
            <TextField
              label="Visible to at least %"
              type="number"
              value={f.visibility}
              onChange={set("visibility")}
              hint="Tells you when fewer vantage points see a prefix, so also when it disappears. Empty means never"
            />
            <TextField
              label="AS numbers that may announce them"
              value={f.origins}
              onChange={set("origins")}
              placeholder="65000 65001"
              hint="Tells you when anybody else does. Empty means that this is not checked"
            />
            <TextField
              label="Upstreams that may carry them"
              value={f.upstreams}
              onChange={set("upstreams")}
              placeholder="174 3356"
              hint="Empty means any"
            />
            <TextField
              label="Vantage points that agree"
              type="number"
              value={f.points}
              onChange={set("points")}
              placeholder="1"
              hint="Before a new prefix or a wrong path counts. One alone can be mistaken"
            />
          </>
        )}
        <SelectField
          label="Severity"
          value={severity}
          options={Object.entries(SEVERITY) as [Monitor["severity"], string][]}
          onChange={setSeverity}
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save monitor
          </button>
        </div>
      </form>
    </Dialog>
  );
}

export function MonitorState({ of: m }: { of: Monitor }) {
  if (!m.enabled) return <Status tone="neutral">Paused</Status>;
  if (m.last_error !== undefined)
    return (
      <Status tone="warning" title={m.last_error}>
        Cannot check
      </Status>
    );
  if (m.open > 0)
    return <Status tone={m.severity === "critical" ? "critical" : "warning"}>{plural(m.open, "finding")}</Status>;
  return m.last_run === undefined ? <Status tone="neutral">Starting</Status> : <Status tone="good">All fine</Status>;
}

export function Monitors() {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const list = useQuery(monitorsQuery);
  const [form, setForm] = useState<Monitor | Omit<MonitorInput, "enabled">>();
  const [removing, setRemoving] = useState<Monitor>();
  const refresh = () => queries.invalidateQueries({ queryKey: ["monitors"] });
  const toggle = useMutation({
    mutationFn: ({ id, name, kind, severity, config, enabled }: Monitor) =>
      call(
        client.PUT("/api/v1/monitors/{id}", {
          params: { path: { id } },
          body: { name, kind, severity, config, enabled: !enabled },
        }),
      ),
    onSuccess: refresh,
  });
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/monitors/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await refresh();
    },
  });
  return (
    <>
      <div className="head">
        <h1>Monitors</h1>
        <p>Conditions of your own. What they find shows under Anomalies and can be sent by an alert rule.</p>
      </div>
      {form !== undefined && <MonitorForm of={form} onClose={() => setForm(undefined)} />}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete monitor"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          Its open findings are resolved.
        </Confirm>
      )}
      {toggle.error !== null && <Notice tone="critical">{errorText(toggle.error)}</Notice>}
      <Load of={list} rows={8}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No monitor yet">
              <p>{operator ? "Start from one of these." : "An operator can add one."}</p>
            </Empty>
          ) : (
            <Table<Monitor>
              label="Monitors"
              rows={l.items}
              id={(m) => m.id}
              find={(m) => `${m.name} ${describe(m)}`}
              columns={[
                {
                  head: "Name",
                  sort: (m) => m.name,
                  cell: (m) => (
                    <Link to="/monitors/$id" params={{ id: String(m.id) }}>
                      {m.name}
                    </Link>
                  ),
                },
                { head: "State", sort: (m) => -m.open, cell: (m) => <MonitorState of={m} /> },
                { head: "Looks for", wide: true, cell: (m) => describe(m) },
                { head: "Severity", cell: (m) => SEVERITY[m.severity] },
                { head: "Checked", cell: (m) => (m.last_run === undefined ? "Not yet" : ago(m.last_run)) },
                ...(operator
                  ? [
                      {
                        head: "Actions",
                        cell: (m: Monitor) => (
                          <span className="row-actions">
                            <button type="button" className="link" onClick={() => setForm(m)}>
                              Edit
                            </button>
                            <button
                              type="button"
                              className="link"
                              disabled={toggle.isPending}
                              onClick={() => toggle.mutate(m)}
                            >
                              {m.enabled ? "Pause" : "Resume"}
                            </button>
                            <button type="button" className="link" onClick={() => setRemoving(m)}>
                              Delete
                            </button>
                          </span>
                        ),
                      },
                    ]
                  : []),
              ]}
            />
          )
        }
      </Load>
      {operator && (
        <section>
          <h2>Add a monitor</h2>
          <ul className="templates">
            {TEMPLATES.map((t) => (
              <li key={t.title}>
                <button type="button" onClick={() => setForm(t.input)}>
                  <strong>{t.title}</strong>
                  <span className="hint">{t.help}</span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}
