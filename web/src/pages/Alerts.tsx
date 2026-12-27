import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type SubmitEvent, useState } from "react";
import { type AlertDestination, type AlertLogEntry, call, client, type Rule, type RuleInput } from "../lib/api";
import { KINDS } from "../lib/bgp";
import { ago, count, plural, stamp } from "../lib/format";
import { monitorsQuery } from "../lib/queries";
import { useServerPages } from "../lib/rows";
import { useCan } from "../lib/session";
import { Confirm, Dialog, Empty, errorText, Load, Notice, SelectField, Status, Table, TextField } from "../ui/base";
import { MaintenanceWindows } from "../ui/Maintenance";
import { SEVERITY, tone } from "./Anomalies";

const SOURCES = [
  ["anomaly", "Anomalies and monitors"],
  ["session", "Router sessions"],
  ["route", "Route changes"],
] as const;

const EVENTS: Record<RuleInput["source"], string[]> = {
  anomaly: ["open", "acknowledged", "resolved"],
  session: ["up", "down"],
  route: ["announce", "withdraw"],
};

export function describeRule(r: Pick<Rule, "source" | "selector">): string {
  const s = r.selector;
  const parts = [
    s.events?.length ? s.events.join(" or ") : "every event",
    s.kinds?.length ? `kinds ${s.kinds.join(", ")}` : "",
    s.min_severity ? `at least ${s.min_severity}` : "",
    s.monitors?.length ? `from ${plural(s.monitors.length, "monitor")}` : "",
    s.routers?.length ? `on ${s.routers.join(", ")}` : "",
    s.query ? `matching ${s.query}` : "",
  ];
  return parts.filter(Boolean).join(", ");
}

const split = (v: string): string[] => v.split(/[\s,]+/).filter(Boolean);

function RuleForm({
  rule,
  destinations,
  onClose,
}: {
  rule: Rule | undefined;
  destinations: AlertDestination[];
  onClose: () => void;
}) {
  const [name, setName] = useState(rule?.name ?? "");
  const [source, setSource] = useState<RuleInput["source"]>(rule?.source ?? "anomaly");
  const [destination, setDestination] = useState(
    String(rule === undefined ? (destinations[0]?.id ?? "") : (rule.destination_id ?? "")),
  );
  const [events, setEvents] = useState<string[]>(rule?.selector.events ?? []);
  const [kinds, setKinds] = useState<string[]>(rule?.selector.kinds ?? []);
  const [monitors, setMonitors] = useState<number[]>(rule?.selector.monitors ?? []);
  const known = useQuery(monitorsQuery);
  const [severity, setSeverity] = useState<string>(rule?.selector.min_severity ?? "");
  const [routers, setRouters] = useState((rule?.selector.routers ?? []).join(" "));
  const [q, setQ] = useState(rule?.selector.query ?? "");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const selector: RuleInput["selector"] = {
        ...(events.length > 0 && { events }),
        ...(source === "anomaly" && kinds.length > 0 && { kinds }),
        ...(source === "anomaly" && monitors.length > 0 && { monitors }),
        ...(source === "anomaly" && severity !== "" && { min_severity: severity as "info" }),
        ...(source !== "anomaly" && split(routers).length > 0 && { routers: split(routers) }),
        ...(source === "route" && { query: q }),
      };
      const body = {
        name,
        source,
        ...(destination !== "" && { destination_id: Number(destination) }),
        enabled: rule?.enabled ?? true,
        selector,
      };
      return rule === undefined
        ? call(client.POST("/api/v1/alerts/rules", { body }))
        : call(client.PUT("/api/v1/alerts/rules/{id}", { params: { path: { id: rule.id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries({ queryKey: ["rules"] });
      onClose();
    },
  });
  const toggle = (list: string[], set: (v: string[]) => void, v: string) =>
    set(list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title={rule === undefined ? "Add rule" : `Edit ${rule.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} required />
        <SelectField
          label="Watch"
          value={source}
          options={SOURCES}
          onChange={(v) => {
            setSource(v);
            setEvents([]);
          }}
        />
        <fieldset>
          <legend>When (none means every event)</legend>
          {EVENTS[source].map((e) => (
            <label key={e} className="check">
              <input type="checkbox" checked={events.includes(e)} onChange={() => toggle(events, setEvents, e)} /> {e}
            </label>
          ))}
        </fieldset>
        {source === "anomaly" && (
          <>
            <SelectField
              label="Lowest severity"
              value={severity}
              options={[
                ["", "Any"],
                ["info", "Notice"],
                ["warning", "Warning"],
                ["critical", "Critical"],
              ]}
              onChange={setSeverity}
            />
            {known.data !== undefined && (
              <fieldset className="kinds">
                <legend>Only from these monitors (none means everything)</legend>
                {known.data.items.length === 0 && (
                  <p className="hint">
                    There is no monitor yet. Add one under <Link to="/monitors">Monitors</Link>, then choose it here.
                  </p>
                )}
                {known.data.items.map((m) => (
                  <label key={m.id} className="check">
                    <input
                      type="checkbox"
                      checked={monitors.includes(m.id)}
                      onChange={() =>
                        setMonitors(monitors.includes(m.id) ? monitors.filter((x) => x !== m.id) : [...monitors, m.id])
                      }
                    />{" "}
                    {m.name}
                  </label>
                ))}
              </fieldset>
            )}
            <fieldset className="kinds">
              <legend>Kinds (none means all)</legend>
              {Object.entries(KINDS).map(([k, v]) => (
                <label key={k} className="check" title={v.help}>
                  <input type="checkbox" checked={kinds.includes(k)} onChange={() => toggle(kinds, setKinds, k)} />{" "}
                  {v.name}
                </label>
              ))}
            </fieldset>
          </>
        )}
        {source !== "anomaly" && (
          <TextField
            label="Routers"
            value={routers}
            onChange={setRouters}
            hint="Names, separated by spaces. Empty means all"
          />
        )}
        {source === "route" && (
          <TextField
            label="Routes that match"
            value={q}
            onChange={setQ}
            required
            hint="The same terms as the search field, like within:203.0.113.0/24 or origin:65000"
          />
        )}
        <SelectField
          label="Send to"
          value={destination}
          options={[["", "This page only"], ...destinations.map((d) => [String(d.id), d.name] as const)]}
          onChange={setDestination}
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save rule
          </button>
        </div>
      </form>
    </Dialog>
  );
}

type Format = keyof typeof FORMATS;
const FORMATS = {
  json: { name: "Webhook, JSON", url: "https://hooks.example.net/bgp", token: "Bearer token, if it needs one" },
  slack: { name: "Slack or Mattermost", url: "https://hooks.slack.com/services/…", token: "" },
  teams: { name: "Microsoft Teams", url: "https://….logic.azure.com/workflows/…", token: "" },
  discord: { name: "Discord", url: "https://discord.com/api/webhooks/…", token: "" },
  alertmanager: {
    name: "Prometheus Alertmanager",
    url: "https://alertmanager.example.net",
    token: "Bearer token, if it needs one",
  },
  alerta: { name: "Alerta", url: "https://alerta.example.net/api", token: "API key" },
  pagerduty: { name: "PagerDuty", url: "", token: "Integration key" },
} as const;

function DestinationForm({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState("");
  const [kind, setKind] = useState<"webhook" | "kafka">("webhook");
  const [url, setUrl] = useState("");
  const [format, setFormat] = useState<Format>("json");
  const [token, setToken] = useState("");
  const [topic, setTopic] = useState("");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () =>
      call(
        client.POST("/api/v1/alerts/destinations", {
          body:
            kind === "webhook"
              ? { name, kind, format, ...(url !== "" && { url }), ...(token !== "" && { token }) }
              : { name, kind, topic },
        }),
      ),
    onSuccess: () => queries.invalidateQueries({ queryKey: ["destinations"] }),
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  if (save.data?.secret !== undefined) {
    return (
      <Dialog title="Destination added" onClose={onClose}>
        <p>
          Every request carries an <code>X-Bgpx-Signature</code> header made with this secret. Copy it now, it is not
          shown again.
        </p>
        <p className="secret">{save.data.secret}</p>
        <div className="actions">
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        </div>
      </Dialog>
    );
  }
  return (
    <Dialog title="Add destination" onClose={onClose}>
      <form onSubmit={submit}>
        {save.isSuccess && <Notice tone="good">Destination added.</Notice>}
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} required />
        <SelectField
          label="Type"
          value={kind}
          options={[
            ["webhook", "Chat, alerting tool or webhook"],
            ["kafka", "Kafka topic"],
          ]}
          onChange={setKind}
        />
        {kind === "webhook" ? (
          <>
            <SelectField
              label="Receiver"
              value={format}
              options={(Object.keys(FORMATS) as Format[]).map((k) => [k, FORMATS[k].name] as const)}
              onChange={setFormat}
            />
            {FORMATS[format].url !== "" && (
              <TextField
                label="URL"
                type="url"
                value={url}
                onChange={setUrl}
                required
                placeholder={FORMATS[format].url}
              />
            )}
            {FORMATS[format].token !== "" && (
              <TextField
                label={FORMATS[format].token}
                type="password"
                autoComplete="off"
                value={token}
                onChange={setToken}
                required={format === "pagerduty"}
              />
            )}
          </>
        ) : (
          <TextField
            label="Topic"
            value={topic}
            onChange={setTopic}
            required
            hint="The topic must exist. Its brokers are set on the server, with BGPX_KAFKA_BROKERS"
          />
        )}
        <div className="actions">
          <button type="button" onClick={onClose}>
            {save.isSuccess ? "Close" : "Cancel"}
          </button>
          <button type="submit" className="primary" disabled={save.isPending || save.isSuccess}>
            Add destination
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function Destinations({ list }: { list: AlertDestination[] }) {
  const admin = useCan("admin");
  const queries = useQueryClient();
  const [removing, setRemoving] = useState<AlertDestination>();
  const test = useMutation({
    mutationFn: (id: number) =>
      call(client.POST("/api/v1/alerts/destinations/{id}/test", { params: { path: { id } } })),
  });
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/alerts/destinations/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await queries.invalidateQueries();
    },
  });
  return (
    <>
      {test.data !== undefined && (
        <Notice tone={test.data.delivered ? "good" : "critical"}>
          {test.data.delivered
            ? "Test event delivered."
            : `Test event not delivered: ${test.data.error ?? "unknown error"}`}
        </Notice>
      )}
      {test.error !== null && <Notice tone="critical">{errorText(test.error)}</Notice>}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete destination"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          Rules that send to it are deleted too.
        </Confirm>
      )}
      <Table
        label="Destinations"
        rows={list}
        id={(d) => d.id}
        columns={[
          { head: "Name", cell: (d) => d.name },
          { head: "Type", cell: (d) => (d.kind === "kafka" ? "Kafka" : "Webhook") },
          { head: "Sends to", wide: true, cell: (d) => d.summary },
          ...(admin
            ? [
                {
                  head: "Actions",
                  cell: (d: AlertDestination) => (
                    <span className="actions start">
                      <button
                        type="button"
                        className="link"
                        disabled={test.isPending}
                        onClick={() => test.mutate(d.id)}
                      >
                        Send test
                      </button>
                      <button type="button" className="link" onClick={() => setRemoving(d)}>
                        Delete
                      </button>
                    </span>
                  ),
                },
              ]
            : []),
        ]}
      />
    </>
  );
}

function Rules({
  list,
  destinations,
  edit,
}: {
  list: Rule[];
  destinations: AlertDestination[];
  edit: (r: Rule) => void;
}) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const refresh = () => queries.invalidateQueries({ queryKey: ["rules"] });
  const toggle = useMutation({
    mutationFn: ({ id, name, source, selector, destination_id, enabled }: Rule) =>
      call(
        client.PUT("/api/v1/alerts/rules/{id}", {
          params: { path: { id } },
          body: { name, source, selector, enabled: !enabled, ...(destination_id !== undefined && { destination_id }) },
        }),
      ),
    onSuccess: refresh,
  });
  const [removing, setRemoving] = useState<Rule>();
  const [clear, setClear] = useState(true);
  const remove = useMutation({
    mutationFn: (id: number) =>
      call(client.DELETE("/api/v1/alerts/rules/{id}", { params: { path: { id }, query: { clear } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await Promise.all([refresh(), queries.invalidateQueries({ queryKey: ["alert-log"] })]);
    },
  });
  return (
    <>
      {toggle.error !== null && <Notice tone="critical">{errorText(toggle.error)}</Notice>}
      {removing !== undefined && (
        <Confirm
          title={`Delete ${removing.name}?`}
          action="Delete rule"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(removing.id)}
          onClose={() => setRemoving(undefined)}
        >
          Events that match it are no longer sent. What it opened in PagerDuty, Alertmanager or Alerta is closed there.
          <label className="check">
            <input type="checkbox" checked={clear} onChange={(e) => setClear(e.target.checked)} /> Also clear its alerts
            from this page
          </label>
        </Confirm>
      )}
      <Table
        label="Rules"
        rows={list}
        id={(r) => r.id}
        columns={[
          { head: "Name", cell: (r) => r.name },
          { head: "Watches", cell: (r) => SOURCES.find(([s]) => s === r.source)?.[1] },
          { head: "Selects", wide: true, cell: (r) => describeRule(r) },
          { head: "Sends to", cell: (r) => destinations.find((d) => d.id === r.destination_id)?.name ?? "This page" },
          {
            head: "State",
            cell: (r) =>
              !r.enabled ? (
                <Status tone="neutral">Paused</Status>
              ) : r.last_error !== undefined ? (
                <Status tone="critical" title={r.last_error}>
                  Failing, {r.failures} in a row
                </Status>
              ) : (
                <Status tone="good">Working</Status>
              ),
          },
          { head: "Sent", num: true, cell: (r) => count(r.delivered) },
          { head: "Last sent", cell: (r) => (r.last_delivery === undefined ? "Never" : ago(r.last_delivery)) },
          ...(operator
            ? [
                {
                  head: "Actions",
                  cell: (r: Rule) => (
                    <span className="actions start">
                      <button type="button" className="link" onClick={() => edit(r)}>
                        Edit
                      </button>
                      <button
                        type="button"
                        className="link"
                        disabled={toggle.isPending}
                        onClick={() => toggle.mutate(r)}
                      >
                        {r.enabled ? "Pause" : "Resume"}
                      </button>
                      <button type="button" className="link" onClick={() => setRemoving(r)}>
                        Delete
                      </button>
                    </span>
                  ),
                },
              ]
            : []),
        ]}
      />
    </>
  );
}

function Alike({ of, onClose }: { of: AlertLogEntry; onClose: () => void }) {
  const list = useQuery({
    queryKey: ["alert-log", "alike", of.id],
    queryFn: () => call(client.GET("/api/v1/alerts/log/{id}/alike", { params: { path: { id: of.id } } })),
  });
  return (
    <Dialog title={`${count(of.count)} alerts within a minute`} onClose={onClose}>
      <Load of={list}>
        {(l) => (
          <Table<AlertLogEntry>
            label="Alerts"
            rows={l.items}
            id={(a) => a.id}
            find={(a) => a.title}
            columns={[{ head: "Alert", sort: (a) => a.title, cell: (a) => a.title }]}
          />
        )}
      </Load>
      <div className="actions">
        <button type="button" onClick={onClose}>
          Close
        </button>
      </div>
    </Dialog>
  );
}

/** Alerts as they fire. The server pushes them, so there is nothing to reload. */
function Log({ rules }: { rules: Rule[] }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [opened] = useState(() => Date.now());
  const [only, setOnly] = useState<{ id: number; name: string }>();
  const [clearing, setClearing] = useState<number>(); // The newest alert that was on the page.
  const of = only !== undefined && { rule: only.id };
  const [query, pages] = useServerPages<AlertLogEntry>(["alert-log", only?.id], (cursor, limit) =>
    call(client.GET("/api/v1/alerts/log", { params: { query: { before: Number(cursor), limit, ...of } } })).then(
      (l) => ({
        items: l.items,
        next: l.items.length === limit ? String(l.items.at(-1)?.id ?? 0) : undefined,
      }),
    ),
  );
  const [alike, setAlike] = useState<AlertLogEntry>();
  const refresh = () => queries.invalidateQueries({ queryKey: ["alert-log"] });
  const clearOne = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/alerts/log/{id}", { params: { path: { id } } })),
    onSettled: refresh, // Somebody else may have been faster.
  });
  const clearAll = useMutation({
    mutationFn: (until: number) => call(client.DELETE("/api/v1/alerts/log", { params: { query: { until, ...of } } })),
    onSuccess: async () => {
      setClearing(undefined);
      await refresh();
    },
  });
  const shown = query.data?.items ?? [];
  // Deleted rules can still have alerts here.
  const names = new Map([
    ...shown.map((a) => [a.rule_id, a.rule] as const),
    ...rules.map((r) => [r.id, r.name] as const),
  ]);
  if (only !== undefined && !names.has(only.id)) names.set(only.id, only.name);
  if (names.size === 0) return null;
  // Later pages do not hold the newest alert, so they offer no button for all.
  const newest = pages.back === undefined ? shown[0]?.id : undefined;
  return (
    <section>
      <div className="head">
        <h2>Live</h2>
        <div className="actions">
          <select
            aria-label="Show alerts of"
            value={only === undefined ? "" : String(only.id)}
            onChange={(e) => {
              const id = Number(e.target.value);
              setOnly(id === 0 ? undefined : { id, name: names.get(id) ?? "" });
            }}
          >
            <option value="">Every rule</option>
            {[...names].map(([id, name]) => (
              <option key={id} value={id}>
                {name}
                {!rules.some((r) => r.id === id) && ", deleted"}
              </option>
            ))}
          </select>
          {operator && newest !== undefined && (
            <button type="button" onClick={() => setClearing(newest)}>
              Clear all
            </button>
          )}
        </div>
      </div>
      {clearOne.error !== null && <Notice tone="critical">{errorText(clearOne.error)}</Notice>}
      {clearing !== undefined && (
        <Confirm
          title={only === undefined ? "Clear every alert?" : `Clear the alerts of ${only.name}?`}
          action="Clear alerts"
          busy={clearAll.isPending}
          error={clearAll.error}
          onConfirm={() => clearAll.mutate(clearing)}
          onClose={() => setClearing(undefined)}
        >
          They leave this page for everybody, also those on later pages. Anomalies stay open, and what was sent to a
          destination stays there.
        </Confirm>
      )}
      {alike !== undefined && <Alike of={alike} onClose={() => setAlike(undefined)} />}
      <Load of={query}>
        {(l) =>
          l.items.length === 0 && pages.back === undefined ? (
            <Empty title="No alert so far">
              <p>The next one appears here by itself.</p>
            </Empty>
          ) : (
            <Table<AlertLogEntry>
              label="Alerts"
              rows={l.items}
              id={(a) => a.id}
              pages={pages}
              columns={[
                {
                  head: "State",
                  cell: (a) =>
                    a.status === "resolved" ? (
                      <Status tone="good">Over</Status>
                    ) : (
                      <Status tone={tone(a.severity)}>{a.status === "event" ? "Event" : SEVERITY[a.severity]}</Status>
                    ),
                },
                {
                  head: "Alert",
                  wide: true,
                  cell: (a) => (
                    <span className={new Date(a.time).getTime() > opened ? "fresh" : undefined}>
                      {a.title}
                      {a.count > 1 && (
                        <>
                          {" "}
                          <button type="button" className="link" onClick={() => setAlike(a)}>
                            and {count(a.count - 1)} more like it
                          </button>
                        </>
                      )}
                    </span>
                  ),
                },
                { head: "Rule", cell: (a) => a.rule },
                { head: "Sent to", cell: (a) => a.destination ?? "This page" },
                { head: "Time", cell: (a) => stamp(a.time) },
                ...(operator
                  ? [
                      {
                        head: "Actions",
                        cell: (a: AlertLogEntry) => (
                          <button
                            type="button"
                            className="link"
                            disabled={clearOne.isPending}
                            onClick={() => clearOne.mutate(a.id)}
                          >
                            Clear
                          </button>
                        ),
                      },
                    ]
                  : []),
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}

export function Alerts() {
  const admin = useCan("admin");
  const operator = useCan("operator");
  const [form, setForm] = useState<"rule" | "destination" | Rule>();
  const rules = useQuery({
    queryKey: ["rules"],
    queryFn: () => call(client.GET("/api/v1/alerts/rules")),
  });
  const destinations = useQuery({
    queryKey: ["destinations"],
    queryFn: () => call(client.GET("/api/v1/alerts/destinations")),
  });
  const known = destinations.data?.items ?? [];
  return (
    <>
      <div className="head">
        <h1>Alerts</h1>
        <p>Rules pick what matters, show it here as it happens, and send it on.</p>
      </div>
      {form === "destination" && <DestinationForm onClose={() => setForm(undefined)} />}
      {form !== undefined && form !== "destination" && (
        <RuleForm rule={form === "rule" ? undefined : form} destinations={known} onClose={() => setForm(undefined)} />
      )}
      <Log rules={rules.data?.items ?? []} />
      <section>
        <div className="head">
          <h2>Rules</h2>
          {operator && (
            <button type="button" className="primary" onClick={() => setForm("rule")}>
              Add rule
            </button>
          )}
        </div>
        <Load of={rules}>
          {(l) =>
            l.items.length === 0 ? (
              <Empty title="No rule yet">
                <p>Add a rule to be told about events, on this page or through a destination.</p>
              </Empty>
            ) : (
              <Rules list={l.items} destinations={known} edit={setForm} />
            )
          }
        </Load>
      </section>
      <MaintenanceWindows />
      <section>
        <div className="head">
          <h2>Destinations</h2>
          {admin && (
            <button type="button" onClick={() => setForm("destination")}>
              Add destination
            </button>
          )}
        </div>
        <Load of={destinations}>
          {(l) =>
            l.items.length === 0 ? (
              <Empty title="No destination yet">
                <p>
                  {admin
                    ? "Send alerts to Slack, Teams, Discord, Alertmanager, Alerta, PagerDuty, Kafka or any webhook."
                    : "An administrator can add one."}
                </p>
              </Empty>
            ) : (
              <Destinations list={l.items} />
            )
          }
        </Load>
      </section>
    </>
  );
}
