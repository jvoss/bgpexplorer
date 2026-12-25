import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { call, client, type Group, query } from "../../lib/api";
import { count, plural } from "../../lib/format";
import { useServerPages } from "../../lib/rows";
import { Empty, Finder, Load, SelectField, Table } from "../../ui/base";
import { one } from "../../lib/scope";
import { ACCESS_FILTER, ACCESS_KEYS, AccessOf } from "./People";
import { RuleForm } from "./Rules";

export function Groups() {
  const { q = "", access = "" } = useSearch({ from: "/admin/$part" });
  const navigate = useNavigate({ from: "/admin/$part" });
  const set = (part: Record<string, string>) =>
    void navigate({ search: (s) => query({ ...s, ...part }), replace: true });
  const [giving, setGiving] = useState<string>();
  const [groups, pages] = useServerPages<Group>(["people", "groups", q, access], async (after, limit) => {
    const p = await call(
      client.GET("/api/v1/groups", {
        params: { query: query({ q, access: one(access, ACCESS_KEYS), after, limit }) },
      }),
    );
    return { ...p, next: p.items.length === limit ? p.items.at(-1)?.name : undefined };
  });
  return (
    <section>
      <div className="head">
        <h2>Groups</h2>
        <p>
          {groups.data?.total !== undefined && `${plural(groups.data.total, "group")}. `}
          They come from your identity provider when people sign in.
        </p>
      </div>
      <div className="filters">
        <Finder label="Group" placeholder="Part of a name" value={q} onChange={(v) => set({ q: v })} />
        <SelectField label="Gives" value={access} options={ACCESS_FILTER} onChange={(v) => set({ access: v })} />
      </div>
      {giving !== undefined && <RuleForm rule={undefined} group={giving} onClose={() => setGiving(undefined)} />}
      <Load of={groups}>
        {({ items }) =>
          items.length === 0 ? (
            <Empty title={q === "" && access === "" ? "No group has been seen yet" : "No group matches"}>
              <p>
                Groups appear here after somebody signs in with single sign-on. An access rule can name them before
                that.
              </p>
            </Empty>
          ) : (
            <Table<Group>
              label="Groups"
              rows={items}
              pages={pages}
              id={(g) => g.name}
              columns={[
                { head: "Group", wide: true, cell: (g) => g.name },
                {
                  head: "People",
                  num: true,
                  cell: (g) => (
                    <Link to="/admin/$part" params={{ part: "people" }} search={{ group: g.name }}>
                      {count(g.people)}
                    </Link>
                  ),
                },
                { head: "Gives", cell: (g) => <AccessOf of={g} /> },
                {
                  head: "By rule",
                  cell: (g) => (g.access === "none" ? "" : (g.rule_name ?? "Server settings")),
                },
                {
                  head: "Action",
                  cell: (g) =>
                    g.access === "none" && (
                      <button type="button" className="link" onClick={() => setGiving(g.name)}>
                        Give access
                      </button>
                    ),
                },
              ]}
            />
          )
        }
      </Load>
    </section>
  );
}
