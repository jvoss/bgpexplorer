import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useState } from "react";
import { type AlertDestination, call, client, type Rule, type RuleInput } from "../lib/api";
import { KINDS } from "../lib/bgp";
import { ago, count } from "../lib/format";
import { useCan } from "../lib/session";
import { Confirm, Dialog, Empty, errorText, Load, Notice, SelectField, Status, Table, TextField } from "../ui/base";

const SOURCES = [
  ["anomaly", "Anomalies"],
  ["session", "Router sessions"],
  ["route", "Route changes"],
] as const;

const EVENTS: Record<RuleInput["source"], string[]> = {
  anomaly: ["opened", "acknowledged", "resolved", "reopened"],
  session: ["up", "down"],
  route: ["announce", "withdraw"],
};

export function describeRule(r: Pick<Rule, "source" | "selector">): string {
  const s = r.selector;
  const parts = [
    s.events?.length ? s.events.join(" or ") : "every event",
    s.kinds?.length ? `kinds ${s.kinds.join(", ")}` : "",
    s.min_severity ? `at least ${s.min_severity}` : "",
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
  const [destination, setDestination] = useState(String(rule?.destination_id ?? destinations[0]?.id ?? ""));
  const [events, setEvents] = useState<string[]>(rule?.selector.events ?? []);
  const [kinds, setKinds] = useState<string[]>(rule?.selector.kinds ?? []);
  const [severity, setSeverity] = useState<string>(rule?.selector.min_severity ?? "");
  const [routers, setRouters] = useState((rule?.selector.routers ?? []).join(" "));
  const [q, setQ] = useState(rule?.selector.query ?? "");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const selector: RuleInput["selector"] = {
        ...(events.length > 0 && { events }),
        ...(source === "anomaly" && kinds.length > 0 && { kinds }),
        ...(source === "anomaly" && severity !== "" && { min_severity: severity as "info" }),
        ...(source !== "anomaly" && split(routers).length > 0 && { routers: split(routers) }),
        ...(source === "route" && { query: q }),
      };
      const body = { name, source, destination_id: Number(destination), enabled: rule?.enabled ?? true, selector };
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
          options={destinations.map((d) => [String(d.id), d.name] as const)}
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

function DestinationForm({ onClose }: { onClose: () => void }) {
  const [name, setName] = useState("");
  const [kind, setKind] = useState<"webhook" | "kafka">("webhook");
  const [url, setUrl] = useState("");
  const [format, setFormat] = useState<"json" | "slack">("json");
  const [topic, setTopic] = useState("");
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () =>
      call(
        client.POST("/api/v1/alerts/destinations", {
          body: kind === "webhook" ? { name, kind, url, format } : { name, kind, topic },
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
            ["webhook", "Webhook"],
            ["kafka", "Kafka topic"],
          ]}
          onChange={setKind}
        />
        {kind === "webhook" ? (
          <>
            <TextField
              label="URL"
              type="url"
              value={url}
              onChange={setUrl}
              required
              placeholder="https://hooks.example.net/bgp"
            />
            <SelectField
              label="Format"
              value={format}
              options={[
                ["json", "JSON events"],
                ["slack", "Slack message"],
              ]}
              onChange={setFormat}
            />
          </>
        ) : (
          <TextField
            label="Topic"
            value={topic}
            onChange={setTopic}
            required
            hint="The brokers are set in the server's configuration"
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
          body: { name, source, selector, destination_id, enabled: !enabled },
        }),
      ),
    onSuccess: refresh,
  });
  const [removing, setRemoving] = useState<Rule>();
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/alerts/rules/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      setRemoving(undefined);
      await refresh();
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
          Events that match it are no longer sent.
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
          { head: "Sends to", cell: (r) => destinations.find((d) => d.id === r.destination_id)?.name },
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

export function Alerts() {
  const admin = useCan("admin");
  const operator = useCan("operator");
  const [form, setForm] = useState<"rule" | "destination" | Rule>();
  const rules = useQuery({
    queryKey: ["rules"],
    queryFn: () => call(client.GET("/api/v1/alerts/rules")),
    refetchInterval: 10_000,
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
        <p>Rules pick events and send them to a webhook or a Kafka topic.</p>
      </div>
      {form === "destination" && <DestinationForm onClose={() => setForm(undefined)} />}
      {form !== undefined && form !== "destination" && (
        <RuleForm rule={form === "rule" ? undefined : form} destinations={known} onClose={() => setForm(undefined)} />
      )}
      <section>
        <div className="head">
          <h2>Rules</h2>
          {operator && known.length > 0 && (
            <button type="button" className="primary" onClick={() => setForm("rule")}>
              Add rule
            </button>
          )}
        </div>
        <Load of={rules}>
          {(l) =>
            l.items.length === 0 ? (
              <Empty title="No rule yet">
                <p>
                  {known.length === 0
                    ? "Add a destination first, then a rule that sends to it."
                    : "Add a rule to be told about events."}
                </p>
              </Empty>
            ) : (
              <Rules list={l.items} destinations={known} edit={setForm} />
            )
          }
        </Load>
      </section>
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
                <p>{admin ? "A destination is a webhook URL or a Kafka topic." : "An administrator can add one."}</p>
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
