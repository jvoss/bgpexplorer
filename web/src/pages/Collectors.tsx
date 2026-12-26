import { Addr } from "../ui/NetBox";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useId, useState } from "react";
import { call, client, type Collector, type Location, type Neighbor, type NeighborInput } from "../lib/api";
import { FAMILIES, familyName } from "../lib/bgp";
import { count, plural } from "../lib/format";
import { collectorsQuery } from "../lib/queries";
import { term } from "../lib/scope";
import { useCan } from "../lib/session";
import { Choice, Confirm, Dialog, Empty, errorText, Field, Load, Notice, Status, Table, TextField } from "../ui/base";
import { Find } from "../ui/route";
import { CollectorList } from "./CollectorList";

const words = (s: string): string[] => s.split(/[\s,]+/).filter(Boolean);
const number = (s: string): number => (s === "" ? 0 : Number(s));
const digits = (n: number | undefined): string => (n === undefined || n === 0 ? "" : String(n));

const neighborsQuery = { queryKey: ["neighbors"], queryFn: () => call(client.GET("/api/v1/neighbors")) } as const;
const locationsQuery = { queryKey: ["locations"], queryFn: () => call(client.GET("/api/v1/locations")) } as const;

interface NeighborFormProps {
  of: Neighbor | undefined;
  locations: Location[];
  collectors: Collector[];
  onClose: () => void;
}

export function NeighborForm({ of, locations, collectors, onClose }: NeighborFormProps) {
  const [protocol, setProtocol] = useState<Neighbor["protocol"]>(of?.protocol ?? "bgp");
  const [address, setAddress] = useState(of?.address ?? "");
  const [name, setName] = useState(of?.name ?? "");
  const [description, setDescription] = useState(of?.description ?? "");
  const [location, setLocation] = useState(of?.location ?? "");
  const [asn, setASN] = useState(digits(of?.asn));
  const [on, setOn] = useState(of?.collectors ?? []);
  const [families, setFamilies] = useState(of?.families ?? []);
  const [password, setPassword] = useState<string>();
  const [addresses, setAddresses] = useState((of?.addresses ?? []).join(" "));
  const [localASN, setLocalASN] = useState(digits(of?.local_asn));
  const [hold, setHold] = useState(digits(of?.hold_time));
  const [ttl, setTTL] = useState(digits(of?.ttl_security));
  const [port, setPort] = useState(digits(of?.port));
  const [connect, setConnect] = useState(of?.connect ?? false);
  const [addPath, setAddPath] = useState(of?.add_path ?? false);
  const places = useId();
  const queries = useQueryClient();
  const range = address.includes("/");
  const bgp = protocol === "bgp";
  const save = useMutation({
    mutationFn: () => {
      const body: NeighborInput = {
        protocol,
        address,
        name,
        description,
        location,
        collectors: on,
        addresses: words(addresses),
        enabled: of?.enabled ?? true,
        ...(bgp && {
          asn: number(asn),
          families,
          local_asn: number(localASN),
          hold_time: number(hold),
          ttl_security: number(ttl),
          port: number(port),
          connect: connect && !range,
          add_path: addPath,
          ...(password !== undefined && { password }),
        }),
      };
      return of === undefined
        ? call(client.POST("/api/v1/neighbors", { body }))
        : call(client.PUT("/api/v1/neighbors/{id}", { params: { path: { id: of.id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries();
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  const toggle = (list: string[], v: string) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);
  return (
    <Dialog title={of === undefined ? "Add a peer" : `Edit ${of.name === "" ? of.address : of.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <Choice
          label="Protocol"
          value={protocol}
          options={[
            ["bgp", "BGP session"],
            ["bmp", "BMP feed"],
          ]}
          onChange={setProtocol}
        />
        <TextField
          label="Address or range"
          value={address}
          onChange={setAddress}
          required
          autoComplete="off"
          hint={
            range
              ? "Any router in this range can connect. Its own hostname becomes its name"
              : "One router, like 10.1.0.1, or a range that any router can connect from, like 10.1.0.0/16"
          }
        />
        <TextField label={range ? "Name of the range" : "Router name"} value={name} onChange={setName} />
        <Field label="Location" hint="Left empty, the address decides, by the ranges of each location">
          {(id, by) => (
            <>
              <input
                id={id}
                aria-describedby={by}
                list={places}
                value={location}
                onChange={(e) => setLocation(e.target.value)}
              />
              <datalist id={places}>
                {locations.map((l) => (
                  <option key={l.id} value={l.name} />
                ))}
              </datalist>
            </>
          )}
        </Field>
        {bgp && <TextField label="AS number" type="number" value={asn} onChange={setASN} hint="Left empty, any AS" />}
        {collectors.length > 0 && (
          <fieldset>
            <legend>Collectors (none means all)</legend>
            {collectors.map((c) => (
              <label key={c.id} className="check">
                <input type="checkbox" checked={on.includes(c.id)} onChange={() => setOn(toggle(on, c.id))} /> {c.id}
              </label>
            ))}
          </fieldset>
        )}
        <details>
          <summary>More settings</summary>
          <div className="more-settings">
            <TextField label="Description" value={description} onChange={setDescription} />
            {!range && (
              <TextField
                label="Other addresses of the router"
                value={addresses}
                onChange={setAddresses}
                hint="Loopbacks that appear as next hops, separated by spaces"
              />
            )}
            <TextField
              label="TCP MD5 password"
              type="password"
              autoComplete="new-password"
              value={password ?? ""}
              onChange={setPassword}
              hint={
                of?.has_password === true
                  ? "One is set. Type to replace it"
                  : bgp
                    ? "Both sides need the same one"
                    : "Only some routers can protect BMP, for example Junos, Arista EOS and Huawei VRP"
              }
            />
            {of?.has_password === true && (
              <label className="check">
                <input
                  type="checkbox"
                  checked={password === ""}
                  onChange={(e) => setPassword(e.target.checked ? "" : undefined)}
                />{" "}
                Remove the password
              </label>
            )}
            {bgp && (
              <>
                <fieldset>
                  <legend>Address families (none means all)</legend>
                  {Object.entries(FAMILIES).map(([f, label]) => (
                    <label key={f} className="check">
                      <input
                        type="checkbox"
                        checked={families.includes(f)}
                        onChange={() => setFamilies(toggle(families, f))}
                      />{" "}
                      {label}
                    </label>
                  ))}
                </fieldset>
                <TextField
                  label="Local AS number"
                  type="number"
                  value={localASN}
                  onChange={setLocalASN}
                  hint="Left empty, the collector's own"
                />
                <TextField label="Hold time in seconds" type="number" value={hold} onChange={setHold} />
                <TextField
                  label="TTL security, hops"
                  type="number"
                  value={ttl}
                  onChange={setTTL}
                  hint="Left empty, it is off"
                />
                <label className="check">
                  <input type="checkbox" checked={addPath} onChange={(e) => setAddPath(e.target.checked)} /> Accept
                  several paths per prefix (ADD-PATH)
                </label>
                {!range && (
                  <label className="check">
                    <input type="checkbox" checked={connect} onChange={(e) => setConnect(e.target.checked)} /> The
                    collector opens the session
                  </label>
                )}
                {!range && connect && <TextField label="Port" type="number" value={port} onChange={setPort} />}
              </>
            )}
          </div>
        </details>
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save peer
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function LocationForm({ of, onClose }: { of: Location | undefined; onClose: () => void }) {
  const [name, setName] = useState(of?.name ?? "");
  const [ranges, setRanges] = useState((of?.ranges ?? []).join(" "));
  const queries = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      const body = { name, ranges: words(ranges) };
      return of === undefined
        ? call(client.POST("/api/v1/locations", { body }))
        : call(client.PUT("/api/v1/locations/{id}", { params: { path: { id: of.id } }, body }));
    },
    onSuccess: async () => {
      await queries.invalidateQueries();
      onClose();
    },
  });
  const submit = (e: SubmitEvent) => {
    e.preventDefault();
    save.mutate();
  };
  return (
    <Dialog title={of === undefined ? "Add a location" : `Edit ${of.name}`} onClose={onClose}>
      <form onSubmit={submit}>
        {save.error !== null && <Notice tone="critical">{errorText(save.error)}</Notice>}
        <TextField label="Name" value={name} onChange={setName} required />
        <TextField
          label="Address ranges"
          value={ranges}
          onChange={setRanges}
          hint="Routers that connect from here belong to this location, like 10.1.0.0/16 2001:db8:1::/48. The most specific range wins"
        />
        <div className="actions">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={save.isPending}>
            Save location
          </button>
        </div>
      </form>
    </Dialog>
  );
}

function use(n: Neighbor) {
  if (!n.enabled) return <Status tone="neutral">Off</Status>;
  if (n.routers === 0) return <Status tone="neutral">Waiting</Status>;
  if (n.dynamic) {
    return (
      <Status tone={n.routers_up === n.routers ? "good" : "warning"}>
        {count(n.routers_up)} of {count(n.routers)} up
      </Status>
    );
  }
  return n.routers_up > 0 ? <Status tone="good">Up</Status> : <Status tone="critical">Down</Status>;
}

type Open<T> = { do: "edit"; of: T | undefined } | { do: "delete"; of: T };

function Peers({ locations, collectors }: { locations: Location[]; collectors: Collector[] }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [open, setOpen] = useState<Open<Neighbor>>();
  const neighbors = useQuery(neighborsQuery);
  const close = () => setOpen(undefined);
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/neighbors/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      close();
      await queries.invalidateQueries();
    },
  });
  const flip = useMutation({
    mutationFn: ({ id, protocol, ...n }: Neighbor) =>
      call(
        client.PUT("/api/v1/neighbors/{id}", {
          params: { path: { id } },
          body: {
            protocol,
            address: n.address,
            name: n.name,
            description: n.description,
            location: n.location,
            collectors: n.collectors,
            addresses: n.addresses,
            enabled: !n.enabled,
            ...(protocol === "bgp" && {
              asn: n.asn,
              families: n.families,
              local_asn: n.local_asn,
              hold_time: n.hold_time,
              ttl_security: n.ttl_security,
              port: n.port,
              connect: n.connect,
              add_path: n.add_path,
            }),
          },
        }),
      ),
    onSuccess: () => queries.invalidateQueries(),
  });
  return (
    <section>
      <div className="head">
        <h2>Peers</h2>
        <p>One router, or a range that any router can connect from. The most specific entry applies.</p>
        {operator && (
          <button type="button" className="primary" onClick={() => setOpen({ do: "edit", of: undefined })}>
            Add peer
          </button>
        )}
      </div>
      {open?.do === "edit" && (
        <NeighborForm of={open.of} locations={locations} collectors={collectors} onClose={close} />
      )}
      {open?.do === "delete" && (
        <Confirm
          title={`Delete ${open.of.name === "" ? open.of.address : open.of.name}?`}
          action="Delete peer"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(open.of.id)}
          onClose={close}
        >
          {open.of.routers_up > 0
            ? `${plural(open.of.routers_up, "router")} will disconnect. The history of their routes stays.`
            : "No router is connected through it."}
        </Confirm>
      )}
      {flip.error !== null && <Notice tone="critical">{errorText(flip.error)}</Notice>}
      <Load of={neighbors}>
        {(l) =>
          l.items.length === 0 ? (
            <Empty title="No peer is set up here">
              <p>
                Add one router, or a range for many. Collectors take changes over at once, without a restart. Peers in a
                collector&apos;s own file keep working and are not listed.
              </p>
            </Empty>
          ) : (
            <Table
              label="Peers"
              rows={l.items}
              id={(n) => n.id}
              find={(n) => `${n.address} ${n.name} ${n.location} ${n.description} ${n.collectors.join(" ")} AS${n.asn}`}
              columns={[
                {
                  head: "Address",
                  sort: (n) => n.address,
                  cell: (n) => <Addr ip={n.address} />,
                },
                { head: "Name", sort: (n) => n.name, cell: (n) => <span title={n.description}>{n.name}</span> },
                { head: "Kind", cell: (n) => `${n.protocol.toUpperCase()} ${n.dynamic ? "range" : "router"}` },
                { head: "State", sort: (n) => n.routers_up, cell: use },
                {
                  head: "Location",
                  sort: (n) => n.location,
                  cell: (n) =>
                    n.location === "" ? (
                      <span className="quiet">By address</span>
                    ) : (
                      <Find q={term("location", n.location)}>{n.location}</Find>
                    ),
                },
                { head: "AS", cell: (n) => (n.asn === 0 ? "Any" : n.asn) },
                { head: "Collectors", cell: (n) => (n.collectors.length === 0 ? "All" : n.collectors.join(", ")) },
                {
                  head: "Families",
                  cell: (n) => (n.families.length === 0 ? "All" : n.families.map(familyName).join(", ")),
                },
                ...(operator
                  ? [
                      {
                        head: "Actions",
                        cell: (n: Neighbor) => (
                          <span className="row-actions">
                            <button type="button" className="link" onClick={() => setOpen({ do: "edit", of: n })}>
                              Edit
                            </button>
                            <button
                              type="button"
                              className="link"
                              disabled={flip.isPending}
                              onClick={() => flip.mutate(n)}
                            >
                              {n.enabled ? "Turn off" : "Turn on"}
                            </button>
                            <button type="button" className="link" onClick={() => setOpen({ do: "delete", of: n })}>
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
    </section>
  );
}

function Locations({ of }: { of: Location[] }) {
  const operator = useCan("operator");
  const queries = useQueryClient();
  const [open, setOpen] = useState<Open<Location>>();
  const close = () => setOpen(undefined);
  const remove = useMutation({
    mutationFn: (id: number) => call(client.DELETE("/api/v1/locations/{id}", { params: { path: { id } } })),
    onSuccess: async () => {
      close();
      await queries.invalidateQueries();
    },
  });
  return (
    <section>
      <div className="head">
        <h2>Locations</h2>
        <p>Routers that connect from a location&apos;s ranges belong to it.</p>
        {operator && (
          <button type="button" onClick={() => setOpen({ do: "edit", of: undefined })}>
            Add location
          </button>
        )}
      </div>
      {open?.do === "edit" && <LocationForm of={open.of} onClose={close} />}
      {open?.do === "delete" && (
        <Confirm
          title={`Delete ${open.of.name}?`}
          action="Delete location"
          busy={remove.isPending}
          error={remove.error}
          onConfirm={() => remove.mutate(open.of.id)}
          onClose={close}
        >
          Its ranges no longer place routers. Sessions stay up.
        </Confirm>
      )}
      {of.length === 0 ? (
        <Empty title="No location yet">
          <p>Name a place and the address ranges its routers connect from. You can then search by location.</p>
        </Empty>
      ) : (
        <Table
          label="Locations"
          rows={of}
          id={(l) => l.id}
          find={(l) => `${l.name} ${l.ranges.join(" ")}`}
          columns={[
            {
              head: "Name",
              sort: (l) => l.name,
              cell: (l) => <Find q={term("location", l.name)}>{l.name}</Find>,
            },
            { head: "Address ranges", wide: true, cell: (l) => <span className="addr">{l.ranges.join(" ")}</span> },
            ...(operator
              ? [
                  {
                    head: "Actions",
                    cell: (l: Location) => (
                      <span className="row-actions">
                        <button type="button" className="link" onClick={() => setOpen({ do: "edit", of: l })}>
                          Edit
                        </button>
                        <button type="button" className="link" onClick={() => setOpen({ do: "delete", of: l })}>
                          Delete
                        </button>
                      </span>
                    ),
                  },
                ]
              : []),
          ]}
        />
      )}
    </section>
  );
}

/** Says whether the collectors work with what this page shows. */
function Rollout({ of: all }: { of: Collector[] }) {
  const of = all.filter((c) => !c.revoked);
  const failed = of.filter((c) => c.config_state === "failed");
  const troubled = of.filter((c) => c.config_state === "problem");
  const waiting = of.filter((c) => c.config_state === "pending");
  if (of.length === 0) return null;
  return (
    <div className="rollout">
      {of
        .filter((c) => c.refused !== undefined && !c.revoked)
        .map((c) => (
          <Notice key={c.id} tone="critical">
            The server refuses {c.id}. {c.refused}
          </Notice>
        ))}
      {failed.map((c) => (
        <Notice key={c.id} tone="critical">
          {c.id} could not apply the changes: {c.config_problem}
        </Notice>
      ))}
      {troubled.map((c) => (
        <Notice key={c.id} tone="warning">
          {c.id} has the settings, but something does not work: {c.config_problem}
        </Notice>
      ))}
      {waiting.length > 0 && (
        <Notice tone="info">
          {waiting.map((c) => c.id).join(", ")} {waiting.length === 1 ? "has" : "have"} yet to take over the latest
          changes. A collector that is offline does so when it returns.
        </Notice>
      )}
      {failed.length + troubled.length + waiting.length === 0 && (
        <Status tone="good">
          {of.length === 1
            ? "The collector uses"
            : of.length === 2
              ? "Both collectors use"
              : `All ${of.length} collectors use`}{" "}
          these settings
        </Status>
      )}
    </div>
  );
}

export function Collectors() {
  const collectors = useQuery(collectorsQuery);
  const locations = useQuery(locationsQuery);
  const list = collectors.data?.items ?? [];
  return (
    <>
      <CollectorList>
        <Rollout of={list} />
      </CollectorList>
      <Peers locations={locations.data?.items ?? []} collectors={list} />
      <Load of={locations}>{(l) => <Locations of={l.items} />}</Load>
    </>
  );
}
