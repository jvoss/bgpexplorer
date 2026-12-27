import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { AccessRule, APIKey, AuditEntry, Person, Sources } from "../../lib/api";
import { as, choose, closed, fill, open, press, pressIn, tick } from "../../test/page";
import { last, on, recording, refuse } from "../../test/server";
import { some } from "../../test/some";
import { opens } from "./Rules";

const person = (more: Partial<Person>): Person => ({
  id: 9,
  username: "bob",
  role: "viewer",
  access: "viewer",
  sso: false,
  disabled: false,
  groups: [],
  sessions: 2,
  created_at: "2026-01-01T00:00:00Z",
  ...more,
});

test("only administrators get in", async () => {
  as("operator");
  await open("/admin/people");
  expect(screen.queryByRole("heading", { name: "People" })).toBeNull();
});

describe("people", () => {
  test("are found by name, group and state", async () => {
    const { user, url } = await open("/admin/people?group=noc");
    await fill(user, "Name", "ada");
    await choose(user, "Access", "Viewer");
    await choose(user, "Signs in with", "Single sign-on");
    await choose(user, "State", "Unused for 90 days");
    await waitFor(() => {
      const q = last("GET").query;
      expect([q.get("q"), q.get("group"), q.get("access"), q.get("kind"), q.get("idle_days")]).toEqual([
        "ada",
        "noc",
        "viewer",
        "sso",
        "90",
      ]);
    });
    on("GET /users", { items: [], total: 0 });
    await press(user, "Group: noc, show all");
    await waitFor(() => expect(url()).not.toContain("group="));
    expect(await screen.findByText("No account matches")).toBeInTheDocument();
  });
  test("get an account", async () => {
    on("POST /users", refuse(422, "Too short."));
    const { user } = await open("/admin/people");
    await press(user, "Add account");
    await fill(user, "Username", "eve");
    await fill(user, "Password", "x");
    await user.selectOptions(within(screen.getByRole("dialog")).getByLabelText("Role"), "admin");
    await press(user, "Add account");
    expect(await screen.findByText("Too short.")).toBeInTheDocument();
    on("POST /users", person({}));
    await press(user, "Add account");
    await closed();
    expect(last("POST").body).toEqual({ username: "eve", password: "x", role: "admin" });
  });
  test("with a password are managed here", async () => {
    on("GET /users", {
      items: [person({}), person({ id: 10, username: "off", disabled: true, sessions: 0 })],
      total: 2,
    });
    on("PUT /users/{id}/password", undefined);
    on("PATCH /users/{id}", refuse(409, "The last administrator."));
    on("DELETE /users/{id}/sessions", undefined);
    const { user } = await open("/admin/people");
    await press(user, "bob");
    await fill(user, "New password", "a long password");
    await press(user, "Set password");
    expect(await screen.findByText(/Password set/)).toBeInTheDocument();
    await press(user, "Disable account");
    expect(await screen.findByText("The last administrator.")).toBeInTheDocument();
    on("PATCH /users/{id}", person({}));
    await user.selectOptions(within(screen.getByRole("dialog")).getByLabelText("Role"), "operator");
    await closed();
    expect(last("PATCH").body).toEqual({ role: "operator", disabled: false });
    await press(user, "bob");
    await press(user, "Sign out everywhere");
    await closed();
    await press(user, "off");
    expect(screen.getByRole("button", { name: "Sign out everywhere" })).toBeDisabled();
    await press(user, "Enable account");
    await closed();
    expect(last("PATCH").body).toEqual({ role: "viewer", disabled: false });
  });
  test("from single sign-on show their groups and activity", async () => {
    on("GET /users", {
      items: [
        person({
          sso: true,
          groups: ["a", "b", "c", "d"],
          access: "limited",
          role: "limited",
          rule_name: "Partners",
          last_login_at: "2026-01-01T00:00:00Z",
        }),
        person({ id: 11, username: "nobody", sso: true, access: "none" }),
        person({ id: 12, username: "server", sso: true }),
      ],
      total: 3,
    });
    const { user, url } = await open("/admin/people");
    expect(screen.getByText("a, b, c and 1 more")).toBeInTheDocument();
    expect(screen.getByText("No rule matches")).toBeInTheDocument();
    await press(user, "nobody");
    expect(screen.getByText("The identity provider sent none.")).toBeInTheDocument();
    await press(user, "Close");
    await press(user, "bob");
    expect(screen.queryByLabelText("New password")).toBeNull();
    await user.click(screen.getByRole("link", { name: "d" }));
    await waitFor(() => expect(url()).toContain("group=d"));
    await press(user, "bob");
    await user.click(screen.getByRole("link", { name: "Show activity" }));
    await waitFor(() => expect(url()).toBe("/admin/audit?who=bob"));
  });
  test("are paged on the server", async () => {
    on("GET /users", { items: Array.from({ length: 25 }, (_, i) => person({ id: i, username: `u${i}` })), total: 60 });
    const { user } = await open("/admin/people");
    await press(user, "Next page");
    await waitFor(() => expect(last("GET").query.get("after")).toBe("u24"));
    await waitFor(() => expect(screen.getByRole("group", { name: /Pages/ })).toHaveTextContent("26 to 50 of 60"));
    await press(user, "Previous page");
    await waitFor(() => expect(screen.getByRole("group", { name: /Pages/ })).toHaveTextContent("1 to 25"));
    await user.selectOptions(screen.getByLabelText("Rows"), "50");
    await waitFor(() => expect(last("GET").query.get("limit")).toBe("50"));
    localStorage.clear();
  });
});

describe("groups and access rules", () => {
  const rules = () => recording<{ items: AccessRule[] }>("GET /access-rules").items;
  test("a rule in words", () => {
    const r = {
      ...some(rules()[0]),
      role: "limited" as const,
      global: true,
      private: false,
      ranges: [],
      vrfs: [],
      search: true,
      history: false,
    };
    expect(opens({ ...r, role: "viewer" })).toContain("Everything");
    expect(opens(r)).toBe("Global table: search");
    expect(opens({ ...r, private: true, ranges: ["10.0.0.0/8"], vrfs: [1, 2], search: false, history: true })).toBe(
      "1 range of the global table, with private addresses and 2 VRFs: look up one address, history",
    );
  });
  test("a group leads to a new rule", async () => {
    on("GET /groups", {
      items: [
        { name: "noc", people: 3, access: "none" },
        { name: "ops", people: 2, access: "operator" },
        { name: "all", people: 9, access: "viewer", rule_name: "Everybody" },
      ],
      total: 3,
    });
    const { user, url } = await open("/admin/groups");
    expect(within(screen.getByRole("region", { name: "Groups" })).getByText("Server settings")).toBeInTheDocument();
    await press(user, "Give access");
    expect(within(await screen.findByRole("dialog")).getByLabelText("Groups")).toHaveValue("noc");
    await press(user, "Cancel");
    await closed();
    on("GET /groups", { items: [], total: 0 });
    await fill(user, "Group", "zzz");
    expect(await screen.findByText("No group matches")).toBeInTheDocument();
    await choose(user, "Gives", "Viewer");
    await waitFor(() => expect(url()).toContain("access=viewer"));
  });
  test("open ranges and VRFs to a group", async () => {
    on("POST /access-rules", refuse(422, "Not a prefix."));
    const { user } = await open("/admin/rules");
    await press(user, "Add access rule");
    await fill(user, "Name", "Partners");
    await press(user, /^Add /, 0);
    await fill(user, "Groups", "partners{Enter}noc");
    await choose(user, "Access", "Limited, sees only what you choose here").catch(() => undefined);
    await tick(user, /Private and reserved/);
    await fill(user, "Only these ranges of the global table", "10.0.0.0/8{Enter}20.0.0.0/8");
    await fill(user, "VRFs", "ACME");
    await press(user, "Add ACME-BRANCH");
    expect(await within(screen.getByRole("dialog")).findByRole("list", { name: "Chosen VRFs" })).toBeInTheDocument();
    await tick(user, /See changes/);
    await tick(user, /what communities mean/);
    await press(user, "Add rule");
    expect(await screen.findByText("Not a prefix.")).toBeInTheDocument();
    expect(last("POST").body).toMatchObject({
      name: "Partners",
      groups: ["partners", "noc"],
      role: "limited",
      private: true,
      ranges: ["10.0.0.0/8", "20.0.0.0/8"],
      vrfs: [2],
      history: true,
      communities: true,
    });
    await press(user, /^Remove/);
    on("GET /vrfs", { items: [], total: 0 });
    await fill(user, "VRFs", "zzz");
    expect(await screen.findByText("No other VRF matches.")).toBeInTheDocument();
    await tick(user, /The global table/);
    await tick(user, /Guests, who did not sign in/);
    on("POST /access-rules", rules()[0]);
    await press(user, "Add rule");
    await closed();
    expect(last("POST").body).toMatchObject({ guests: true, groups: [], global: false, vrfs: [] });
  });
  test("are edited and deleted", async () => {
    const [r] = rules() as [AccessRule];
    on("GET /access-rules", {
      items: [
        { ...r, id: 1, name: "Many", guests: false, groups: ["a", "b", "c", "d", "e"], enabled: false },
        { ...r, id: 2, name: "All", guests: true },
      ],
    });
    on("PUT /access-rules/{id}", r);
    on("DELETE /access-rules/{id}", undefined);
    const { user } = await open("/admin/rules");
    expect(screen.getByText("a, b, c, d and 1 more")).toBeInTheDocument();
    await pressIn(user, /^Many/, "Edit");
    await tick(user, "Rule is on");
    await press(user, "Save changes");
    await closed();
    expect(last("PUT").body).toMatchObject({ enabled: true });
    await pressIn(user, /^All/, "Delete");
    await press(user, "Delete rule");
    await closed();
    on("GET /access-rules", { items: [] });
    await open("/admin/rules");
    expect(screen.getByText("Only people with an account can sign in")).toBeInTheDocument();
  });
});

test("shared keys", async () => {
  const key: APIKey = {
    id: 1,
    name: "Grafana",
    hint: "bgpx_x",
    role: "viewer",
    created_by: "ada",
    personal: false,
    created_at: "2026-01-01T00:00:00Z",
    expires_at: "2099-01-01T00:00:00Z",
  };
  on("GET /api-keys", {
    items: [
      key,
      {
        ...key,
        id: 2,
        name: "Gone",
        personal: true,
        revoked_at: "2026-01-01T00:00:00Z",
        last_used_at: "2026-01-01T00:00:00Z",
      },
    ],
    lasting_allowed: false,
  });
  on("POST /api-keys", refuse(422, "Name it."));
  on("DELETE /api-keys/{id}", undefined);
  const { user } = await open("/admin/keys");
  expect(screen.getByText("Shared, made by ada")).toBeInTheDocument();
  expect(screen.getByText(/^Until /)).toBeInTheDocument();
  await press(user, "Create shared key");
  await fill(user, "Name", "x");
  await press(user, "Create key");
  expect(await screen.findByText("Name it.")).toBeInTheDocument();
  await press(user, "Cancel");
  await pressIn(user, "Grafana", "Revoke");
  await press(user, "Revoke key");
  await closed();
  on("GET /api-keys", { items: [], lasting_allowed: false });
  await choose(user, "State", "Revoked or expired");
  expect(await screen.findByText("No API key matches")).toBeInTheDocument();
});

test("outside sources", async () => {
  const s = recording<Sources>("GET /sources");
  on("GET /sources", {
    sources: s.sources,
    policy: {
      ...s.policy,
      enabled: ["ripestat"],
      ranges: [],
      updated_at: "2026-01-01T00:00:00Z",
      updated_by: "admin",
    },
  });
  on("PUT /sources", s);
  const { user } = await open("/admin/sources");
  await user.click(screen.getByRole("switch", { name: /PeeringDB/ }));
  // Exactly these: the server refuses a field that it does not know, such as who changed it last.
  await waitFor(() =>
    expect(last("PUT").body).toEqual({ allow_private: false, ranges: [], enabled: ["ripestat", "peeringdb"] }),
  );
  await user.click(screen.getByRole("switch", { name: /RIPEstat/ }));
  await waitFor(() => expect(last("PUT").body).toMatchObject({ enabled: [] }));
  await user.click(screen.getByRole("switch", { name: /private and reserved/ }));
  await waitFor(() => expect(last("PUT").body).toEqual({ allow_private: true, ranges: [], enabled: ["ripestat"] }));
  await fill(user, "Ask only about these ranges", "8.8.8.0/24");
  await press(user, "Save ranges");
  expect(await screen.findByText("Ranges saved.")).toBeInTheDocument();
  expect(last("PUT").body).toEqual({ allow_private: false, ranges: ["8.8.8.0/24"], enabled: ["ripestat"] });
  on("PUT /sources", refuse(422, "Not a prefix."));
  await press(user, "Save ranges");
  expect(await screen.findByText("Not a prefix.")).toBeInTheDocument();
  await user.click(screen.getByRole("switch", { name: /PeeringDB/ }));
  await waitFor(() => expect(screen.getAllByText("Not a prefix.")).toHaveLength(2));
});

test("NetBox", async () => {
  on("POST /netbox/test", refuse(422, "NetBox refused the token."));
  const { user } = await open("/admin/netbox");
  await user.click(screen.getByRole("switch"));
  await fill(user, "Address of NetBox", "https://netbox.example.net");
  await fill(user, "API token", "t");
  await fill(user, "Ask only about these ranges", "10.0.0.0/8");
  await user.click(screen.getByText(/certificate of our own/));
  await fill(user, "Certificate of the authority", "PEM");
  await press(user, "Test connection");
  expect(await screen.findByText("NetBox refused the token.")).toBeInTheDocument();
  on("POST /netbox/test", { version: "4.2" });
  await press(user, "Test connection");
  expect(await screen.findByText(/Connected to NetBox 4.2/)).toBeInTheDocument();
  on("PUT /netbox", {});
  on("GET /netbox", {
    url: "https://netbox.example.net",
    enabled: true,
    ranges: ["10.0.0.0/8"],
    has_token: true,
    ca: "PEM",
    updated_at: "2026-01-01T00:00:00Z",
    updated_by: "ada",
  });
  await press(user, "Save settings");
  expect(await screen.findByText(/by ada/)).toBeInTheDocument();
  expect(last("PUT").body).toMatchObject({
    url: "https://netbox.example.net",
    token: "t",
    ranges: ["10.0.0.0/8"],
    enabled: true,
    ca: "PEM",
  });
});

test("NetBox tells where routers are", async () => {
  const settings = {
    url: "https://netbox.example.net",
    enabled: true,
    ranges: ["10.0.0.0/8"],
    has_token: true,
    ca: "",
    places_every: 45,
    updated_at: "2026-01-01T00:00:00Z",
  };
  on("GET /netbox", settings);
  const items = [
    { router: "rr1", address: "10.0.0.1", device: "ber-rr1", netbox: "Berlin", location: "Berlin" },
    { router: "rr2", address: "10.0.0.2", netbox: "Paris", given: "Lyon", location: "Lyon" },
  ];
  on("POST /netbox/places/preview", { items });
  const { user } = await open("/admin/netbox");
  expect(screen.queryByText("Locations from NetBox")).not.toBeInTheDocument();
  await user.selectOptions(screen.getByLabelText("Location of a router comes from"), "Region");
  expect(screen.queryByLabelText("Name of the custom field")).not.toBeInTheDocument();
  await user.selectOptions(screen.getByLabelText("Location of a router comes from"), "Custom field of the site");
  await fill(user, "Name of the custom field", "city");
  await press(user, "Preview locations");
  expect(await screen.findByText("Lyon, set here")).toBeInTheDocument();
  expect(screen.getByText("Not found")).toBeInTheDocument();
  expect(last("POST").body).toMatchObject({ places: "site-custom", places_field: "city", places_every: 45 });

  await user.selectOptions(screen.getByLabelText("Sync"), "Every day");
  on("PUT /netbox", {});
  on("GET /netbox", {
    ...settings,
    places: "site-custom",
    places_field: "city",
    places_every: 1440,
    updated_at: "2026-01-02T00:00:00Z",
  });
  on("GET /netbox/places", { items, problem: "NetBox refused the token" });
  await press(user, "Save settings");
  expect(await screen.findByText(/The first sync starts/)).toBeInTheDocument();
  expect(last("PUT").body).toMatchObject({ places_every: 1440 });
  expect(screen.getByText(/did not work: NetBox refused/)).toBeInTheDocument();
  on("GET /netbox/places", { items, synced_at: new Date().toISOString() });
  on("POST /netbox/places/sync", {});
  await press(user, "Sync now");
  expect(await screen.findByText(/1 of 2 routers found/)).toBeInTheDocument();
  on("POST /netbox/places/sync", refuse(502, "The locations were kept as they are."));
  await press(user, "Sync now");
  expect(await screen.findByText("The locations were kept as they are.")).toBeInTheDocument();
});

test("the audit log leads from one entry to all of a person", async () => {
  const [e] = recording<{ items: AuditEntry[] }>("GET /audit").items as [AuditEntry];
  on("GET /audit", { items: [{ ...e, actor: "ada", detail: { a: "b", c: [1] } }] });
  const { user, url } = await open("/admin/audit");
  expect(screen.getByText(/c: \[1\]/)).toBeInTheDocument();
  await press(user, "ada");
  await waitFor(() => expect(url()).toContain("who=ada"));
  on("GET /audit", { items: [] });
  await fill(user, "Action", "x");
  expect(await screen.findByText("Nothing recorded for this")).toBeInTheDocument();
});

describe("signing in with a password", () => {
  const state = (part: object) => ({ passwords: true, fixed: false, available: true, ...part });
  const label = /Accounts of this site can sign in/;
  test("has no switch without single sign-on", async () => {
    await open("/admin/people");
    expect(screen.queryByRole("switch", { name: label })).toBeNull();
  });
  test("is turned off after a warning, and on again", async () => {
    on("GET /sign-in", state({}));
    on("GET /auth/me", { name: "ada", role: "admin", via: "sso" });
    const { user } = await open("/admin/people");
    await user.click(screen.getByRole("switch", { name: label }));
    expect(screen.getByRole("dialog")).toHaveTextContent("signed out");
    on("PUT /sign-in", refuse(409, "Not now."));
    await press(user, "Turn off");
    expect(await screen.findByText("Not now.")).toBeInTheDocument();
    on("PUT /sign-in", state({ passwords: false }));
    on("GET /sign-in", state({ passwords: false, updated_by: "ada", updated_at: "2026-12-27T20:00:00Z" }));
    await press(user, "Turn off");
    await closed();
    expect(last("PUT").body).toEqual({ passwords: false });
    expect(await screen.findByText(/by ada/)).toBeInTheDocument();
    await user.click(screen.getByRole("switch", { name: label }));
    await waitFor(() => expect(last("PUT").body).toEqual({ passwords: true }));
  });
  test("cannot be turned off by somebody who used one", async () => {
    on("GET /sign-in", state({}));
    await open("/admin/people");
    expect(screen.getByRole("switch", { name: label })).toBeDisabled();
    expect(screen.getByText(/Sign in through single sign-on to turn this off/)).toBeInTheDocument();
  });
  test("shows when the server decides", async () => {
    on("GET /sign-in", state({ passwords: false, fixed: true }));
    await open("/admin/people");
    expect(screen.getByRole("switch", { name: label })).toBeDisabled();
    expect(screen.getByText(/BGPX_DISABLE_PASSWORD_LOGIN/)).toBeInTheDocument();
  });
});
