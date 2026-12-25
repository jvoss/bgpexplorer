import { useQuery } from "@tanstack/react-query";
import { call, client } from "../../lib/api";
import { Load, Table } from "../../ui/base";

/** What the server was started with. It is read-only, because it lives in the environment of the server. */
export function ServerSettings() {
  const settings = useQuery({
    queryKey: ["server-settings"],
    queryFn: () => call(client.GET("/api/v1/server-settings")),
    staleTime: 300_000,
  });
  return (
    <section>
      <div className="head">
        <h2>Server settings</h2>
        <p>Set in the environment of the server. Change them there and start it again.</p>
      </div>
      <Load of={settings}>
        {({ items }) => (
          <Table
            label="Server settings"
            rows={items}
            id={(s) => s.name}
            find={(s) => `${s.name} ${s.value ?? ""}`}
            columns={[
              { head: "Name", sort: (s) => s.name, cell: (s) => <code>{s.name}</code> },
              {
                head: "Value",
                wide: true,
                cell: (s) =>
                  s.secret ? (
                    s.set ? (
                      "Set, not shown"
                    ) : (
                      "Not set"
                    )
                  ) : s.value === undefined || s.value === "" ? (
                    "Not set"
                  ) : (
                    <span className="raw">{s.value}</span>
                  ),
              },
              { head: "From", sort: (s) => (s.set ? 0 : 1), cell: (s) => (s.set ? "Environment" : "Default") },
            ]}
          />
        )}
      </Load>
    </section>
  );
}
