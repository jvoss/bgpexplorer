import { useQuery } from "@tanstack/react-query";
import { call, client, type NetBoxPrefix } from "../lib/api";
import { owner, useNetBox, useNetBoxAddress } from "../lib/netbox";
import { Load, Table } from "./base";

/** The name that NetBox has for an address, to stand beside it. */
export function Owner({ ip }: { ip: string | undefined }) {
  const known = useNetBoxAddress(ip);
  const name = known === undefined ? "" : owner(known);
  if (name === "") return null;
  return (
    <span className="hint" title={[known?.site, known?.description].filter(Boolean).join(", ")}>
      {name}
    </span>
  );
}

export const Addr = ({ ip }: { ip: string | undefined }) => (
  <>
    <span className="addr">{ip}</span> <Owner ip={ip} />
  </>
);

const page = (url: string | undefined, text: string) =>
  url === undefined ? (
    text
  ) : (
    <a href={url} target="_blank" rel="noreferrer">
      {text}
    </a>
  );

/** What NetBox documents about a destination. Shows nothing where it has nothing to say. */
export function InNetBox({ resource }: { resource: string }) {
  const on = useNetBox();
  const host = resource.includes("/") ? undefined : resource;
  const address = useNetBoxAddress(host);
  const found = useQuery({
    queryKey: ["netbox-prefixes", resource],
    queryFn: () => call(client.GET("/api/v1/netbox/prefixes", { params: { query: { resource } } })),
    enabled: on,
    staleTime: 600_000,
    retry: false,
  });
  if (!on || (found.error === null && (found.data?.items ?? []).length === 0 && address === undefined)) return null;
  return (
    <section>
      <div className="head">
        <h2>In NetBox</h2>
        {address !== undefined && (
          <p>
            {page(address.url, address.address)} is{" "}
            {[owner(address), address.site && `at ${address.site}`, address.description].filter(Boolean).join(", ") ||
              "documented without details"}
          </p>
        )}
      </div>
      <Load of={found}>
        {({ items }) =>
          items.length === 0 ? null : (
            <Table<NetBoxPrefix>
              label="Prefixes in NetBox"
              rows={items}
              id={(p) => p.url ?? `${p.prefix} ${p.vrf ?? ""}`}
              columns={[
                { head: "Prefix", cell: (p) => <span className="addr">{page(p.url, p.prefix)}</span> },
                { head: "Description", wide: true, cell: (p) => p.description },
                { head: "Status", cell: (p) => p.status },
                { head: "Role", cell: (p) => p.role },
                { head: "Site", cell: (p) => p.site },
                { head: "Tenant", cell: (p) => p.tenant },
                { head: "VRF", cell: (p) => p.vrf },
                { head: "VLAN", cell: (p) => p.vlan },
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}
