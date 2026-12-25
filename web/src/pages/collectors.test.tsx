import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Collector, CollectorKey, Joining } from "../lib/api";
import { as, closed, fill, open, press, pressIn, tick } from "../test/page";
import { some } from "../test/some";
import { last, on, recording, refuse, sent } from "../test/server";

const KEY = `SHA256:${"B".repeat(43)}`;
const now = new Date().toISOString();
const joining = (more: Partial<Joining>): Joining => ({ ...recording<Joining>("GET /collector-joining"), ...more });
const asks: CollectorKey = {
  fingerprint: KEY,
  state: "waiting",
  name: "fra-1",
  location: "Frankfurt",
  version: "1",
  remote_address: "192.0.2.9:5555",
  first_seen: now,
  last_seen: now,
};
const collector = (more: Partial<Collector>): Collector => ({
  ...some(recording<{ items: Collector[] }>("GET /collectors").items[0]),
  ...more,
});

describe("collectors", () => {
  test("a command that asks to join", async () => {
    on("PUT /collector-joining", {});
    on("GET /collector-joining", joining({ address: "bgp.example.net:7443", address_guessed: false }));
    const { user } = await open("/collectors");
    await press(user, "Add collector");
    expect(screen.queryByRole("textbox", { name: "Address of this server" })).toBeNull();
    expect(screen.getByText("bgp.example.net:7443")).toBeInTheDocument();
    expect(screen.getByText(/^Set by BGPX_COLLECTOR_ADDRESS/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Show command" })).toBeDisabled();
    await fill(user, "Name", "fra-1");
    await press(user, "Show command");
    const text = (await screen.findByLabelText("Command")).textContent;
    expect(text).toContain("-e BGPX_SERVER=bgp.example.net:7443");
    expect(text).toContain(`-e BGPX_SERVER_KEY=SHA256:${"A".repeat(43)}`);
    expect(text).toContain("-e BGPX_COLLECTOR_NAME=fra-1");
    expect(text).not.toContain("CODE");
    expect(last("PUT").body).toEqual({ enabled: true, ranges: [] });
    await press(user, "Done");
    await closed();
  });

  test("says that the address is a guess", async () => {
    on("GET /collector-joining", joining({ address: "", address_guessed: true }));
    const { user } = await open("/collectors");
    await press(user, "Add collector");
    expect(screen.getByText(`${location.hostname}:7443`)).toBeInTheDocument();
    expect(screen.getByText(/another one, set BGPX_COLLECTOR_ADDRESS/)).toBeInTheDocument();
  });

  test("a one-time code, also for a name that is taken", async () => {
    on("GET /collector-joining", joining({ address: "bgp.example.net:7443" }));
    on("POST /collector-joining/codes", { code: "ABCDEF", expires_at: now });
    const { user } = await open("/collectors");
    await press(user, "Add collector");
    await press(user, "With a one-time code");
    await fill(user, "Name", "edge-1");
    await fill(user, "AS number", "64500");
    await fill(user, "Router ID", "192.0.2.10");
    await tick(user, "Receive BMP");
    expect(screen.getByRole("button", { name: "Show command" })).toBeDisabled();
    await tick(user, /Take the place/);
    await press(user, "Show command");
    expect((await screen.findByLabelText("Command")).textContent).toContain("-e BGPX_JOIN_CODE=ABCDEF");
    expect(last("POST").body).toMatchObject({
      id: "edge-1",
      replace: true,
      asn: 64500,
      router_id: "192.0.2.10",
      bmp_port: 11019,
      bgp_port: 179,
    });
    expect(sent.some((s) => s.method === "PUT")).toBe(false);
  });

  test("accepts one after its key was compared", async () => {
    on("GET /collector-joining", joining({ enabled: true, requests: [asks] }));
    on(
      "POST /collector-joining/requests/" + encodeURIComponent(KEY) + "/accept",
      refuse(409, "There is a collector with this name already."),
    );
    const { user } = await open("/collectors");
    await press(user, "Accept…");
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(KEY)).toBeInTheDocument();
    await fill(user, "AS number", "64500");
    expect(screen.getByLabelText("Router ID")).toHaveValue("192.0.2.9");
    await press(user, "Accept collector");
    expect(await screen.findByText(/already\./)).toBeInTheDocument();
    on("POST /collector-joining/requests/" + encodeURIComponent(KEY) + "/accept", {});
    await press(user, "Accept collector");
    await closed();
    expect(last("POST").body).toMatchObject({ id: "fra-1", location: "Frankfurt", asn: 64500, replace: false });
  });

  test("one that replaces another keeps its settings", async () => {
    on("GET /collector-joining", joining({ enabled: true, requests: [asks] }));
    on("GET /collectors", {
      items: [collector({ id: "fra-1", joined: true, asn: 64999, router_id: "198.51.100.7", bmp_port: 5000 })],
    });
    const { user } = await open("/collectors");
    await press(user, "Accept…");
    await tick(user, /Take the place/);
    expect(screen.getByLabelText("AS number")).toHaveValue(64999);
    expect(screen.getByLabelText("Router ID")).toHaveValue("198.51.100.7");
    expect(screen.getByLabelText("Receive BMP")).toBeChecked();
  });

  test("replaces the key of the server", async () => {
    on("POST /collector-joining/server-key", refuse(503, "Not now."));
    const { user } = await open("/collectors");
    await press(user, "Who may ask");
    await user.click(screen.getByText("Key of this server"));
    await press(user, "Replace key…");
    await press(user, "Replace key");
    expect(await screen.findByText("Not now.")).toBeInTheDocument();
    on("POST /collector-joining/server-key", {});
    await press(user, "Replace key");
    await closed();
    on("GET /collector-joining", joining({ problem: "The server's key cannot be read.", unreadable: true }));
    await open("/collectors");
    expect((await screen.findAllByRole("button", { name: "Replace key…" })).length).toBe(1);
  });

  test("refuses one, and deletes a code", async () => {
    const code = {
      id: 7,
      settings: {
        ...collector({}),
        id: "sin-1",
        asn: 0,
        router_id: "",
        listen: [],
        bgp_port: 179,
        bmp_port: 0,
        max_prefixes: 0,
      },
      replace: false,
      created_by: "ada",
      created_at: now,
      expires_at: now,
    };
    on(
      "GET /collector-joining",
      joining({ requests: [asks, { ...asks, fingerprint: "SHA256:x", name: "", state: "refused" }], codes: [code] }),
    );
    on("POST /collector-joining/requests/" + encodeURIComponent(KEY) + "/refuse", {});
    on("DELETE /collector-joining/codes/{id}", {});
    const { user } = await open("/collectors");
    await press(user, "Refuse");
    await waitFor(() => expect(last("POST").path).toContain("/refuse"));
    expect(screen.getByText("No name")).toBeInTheDocument();
    await press(user, "Delete code");
    await waitFor(() => expect(last("DELETE").path).toContain("/codes/7"));
  });

  test("who may ask", async () => {
    on("PUT /collector-joining", refuse(422, "Not a range."));
    const { user } = await open("/collectors");
    await press(user, "Who may ask");
    await tick(user, /New collectors may ask/);
    await fill(user, "From these addresses", "10.0.0.0/8, 192.0.2.7");
    await press(user, "Save");
    expect(await screen.findByText("Not a range.")).toBeInTheDocument();
    expect(last("PUT").body).toMatchObject({ enabled: true, ranges: ["10.0.0.0/8", "192.0.2.7"] });
    on("PUT /collector-joining", {});
    await press(user, "Save");
    await closed();
  });

  test("changes, revokes, restores and removes", async () => {
    const mine = collector({
      id: "fra-1",
      joined: true,
      asn: 64500,
      router_id: "192.0.2.10",
      bmp_port: 11019,
      bgp_port: 179,
      listen: [],
    });
    on("GET /collectors", { items: [mine] });
    for (const op of [
      "PUT /collectors/fra-1",
      "POST /collectors/fra-1/revoke",
      "POST /collectors/fra-1/restore",
      "DELETE /collectors/fra-1",
    ])
      on(op, {});
    const { user } = await open("/collectors");
    expect(await screen.findByText("BGP as AS64500, BMP on port 11019")).toBeInTheDocument();
    const table = "BGP as AS64500";
    await pressIn(user, table, "Edit");
    await fill(user, "Location", "Munich");
    await press(user, "Save collector");
    await closed();
    expect(last("PUT").body).toMatchObject({ location: "Munich", asn: 64500, bmp_port: 11019 });
    await pressIn(user, table, "Revoke");
    await press(user, "Revoke access");
    await closed();
    expect(last("POST").path).toContain("/revoke");
    on("GET /collectors", {
      items: [{ ...mine, revoked: true, connected: false, bmp_port: undefined, asn: undefined }],
    });
    await open("/collectors");
    expect((await screen.findAllByText("Access revoked")).length).toBeGreaterThan(0);
  });

  test("lets one in again, and removes it", async () => {
    on("GET /collectors", { items: [collector({ id: "fra-1", joined: true, revoked: true, connected: false })] });
    on("POST /collectors/fra-1/restore", {});
    on("DELETE /collectors/fra-1", refuse(409, "Stop this collector first."));
    const { user } = await open("/collectors");
    await press(user, "Let in again");
    await waitFor(() => expect(last("POST").path).toContain("/restore"));
    await pressIn(user, "Access revoked", "Remove");
    await press(user, "Remove collector");
    expect(await screen.findByText("Stop this collector first.")).toBeInTheDocument();
    on("DELETE /collectors/fra-1", {});
    await press(user, "Remove collector");
    await closed();
  });

  test("says why none can be added, and shows none to others", async () => {
    on("GET /collector-joining", joining({ problem: "Set BGPX_SECRET_KEY on the server first." }));
    on("GET /collectors", { items: [] });
    await open("/collectors");
    expect(await screen.findByText(/Set BGPX_SECRET_KEY/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add collector" })).toBeDisabled();
    expect(await screen.findByText("No collector yet")).toBeInTheDocument();
  });

  test("operators cannot manage them", async () => {
    as("operator");
    await open("/collectors");
    await screen.findByRole("heading", { name: "Collectors" });
    expect(screen.queryByRole("button", { name: "Add collector" })).toBeNull();
    expect(sent.some((s) => s.path.includes("collector-joining"))).toBe(false);
  });

  test("the start page tells that one waits", async () => {
    on("GET /collector-joining", joining({ requests: [asks] }));
    await open("/");
    expect(await screen.findByText(/A collector waits for approval/)).toBeInTheDocument();
  });
});
