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
  test("a command with nothing but the address", async () => {
    on("GET /collector-joining", joining({ enabled: true, address: "bgp.example.net:7443", address_guessed: false }));
    const { user } = await open("/collectors");
    await press(user, "Connect a collector");
    expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();
    const text = (await screen.findByLabelText("Command")).textContent;
    expect(text).toContain("-e BGPX_SERVER=bgp.example.net:7443");
    expect(text).not.toContain("BGPX_SERVER_KEY");
    expect(screen.getByText(/BGPX_SERVER_ADDRESS on the server sets it/)).toBeInTheDocument();
    expect(screen.getByText(`-e BGPX_SERVER_KEY=SHA256:${"A".repeat(43)}`)).toBeInTheDocument();
    await press(user, "Done");
    await closed();
    expect(sent.some((s) => s.method !== "GET")).toBe(false);
  });

  test("the page itself shows the command while there is none", async () => {
    on("GET /collector-joining", joining({ enabled: true, address: "", address_guessed: true }));
    on("GET /collectors", { items: [] });
    await open("/collectors");
    expect((await screen.findByLabelText("Command")).textContent).toContain(`BGPX_SERVER=${location.hostname}:7443`);
    expect(screen.getByText(/need another one, set BGPX_SERVER_ADDRESS/)).toBeInTheDocument();
  });

  test("says when nobody may ask", async () => {
    on("GET /collector-joining", joining({ enabled: false }));
    const { user } = await open("/collectors");
    expect(await screen.findByText(/may not ask to join/)).toBeInTheDocument();
    await press(user, "Change this…");
    expect(await screen.findByRole("checkbox", { name: /New collectors may ask/ })).not.toBeChecked();
  });

  test("one from the chart is not edited here", async () => {
    on("GET /collectors", { items: [collector({ id: "kind-1", joined: true, own_settings: true, revoked: false })] });
    await open("/collectors");
    const row = within(some((await screen.findByText("Set in its own file")).closest("tr") ?? undefined));
    expect(row.getByRole("button", { name: "Revoke" })).toBeInTheDocument();
    expect(row.queryByRole("button", { name: "Edit" })).toBeNull();
  });

  test("approves one after its key was compared", async () => {
    on("GET /collector-joining", joining({ enabled: true, requests: [asks] }));
    on(
      "POST /collector-joining/requests/" + encodeURIComponent(KEY) + "/accept",
      refuse(409, "There is a collector with this name already."),
    );
    const { user } = await open("/collectors");
    await press(user, "Approve…");
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(KEY)).toBeInTheDocument();
    expect(within(dialog).getByText(/key of the server that it talks to/)).toBeInTheDocument();
    await fill(user, "AS number", "64500");
    expect(screen.getByLabelText("Router ID")).toHaveValue("192.0.2.9");
    await press(user, "Approve collector");
    expect(await screen.findByText(/already\./)).toBeInTheDocument();
    on("POST /collector-joining/requests/" + encodeURIComponent(KEY) + "/accept", {});
    await press(user, "Approve collector");
    await closed();
    expect(last("POST").body).toMatchObject({ id: "fra-1", location: "Frankfurt", asn: 64500, replace: false });
  });

  test("one that replaces another keeps its settings", async () => {
    on("GET /collector-joining", joining({ enabled: true, requests: [asks] }));
    on("GET /collectors", {
      items: [collector({ id: "fra-1", joined: true, asn: 64999, router_id: "198.51.100.7", bmp_port: 5000 })],
    });
    const { user } = await open("/collectors");
    await press(user, "Approve…");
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

  test("denies one", async () => {
    on(
      "GET /collector-joining",
      joining({ requests: [asks, { ...asks, fingerprint: "SHA256:x", name: "", state: "refused" }] }),
    );
    on("POST /collector-joining/requests/" + encodeURIComponent(KEY) + "/refuse", {});
    const { user } = await open("/collectors");
    await press(user, "Deny");
    await waitFor(() => expect(last("POST").path).toContain("/refuse"));
    expect(screen.getByText("No name")).toBeInTheDocument();
    expect(screen.getByText("Denied")).toBeInTheDocument();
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

  test("says why none can join, and shows none to others", async () => {
    on("GET /collector-joining", joining({ problem: "Set BGPX_SECRET_KEY on the server first." }));
    on("GET /collectors", { items: [] });
    await open("/collectors");
    expect(await screen.findByText(/Set BGPX_SECRET_KEY/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Connect a collector" })).toBeDisabled();
    expect(await screen.findByText("No collector yet")).toBeInTheDocument();
  });

  test("operators cannot manage them", async () => {
    as("operator");
    await open("/collectors");
    await screen.findByRole("heading", { name: "Collectors" });
    expect(screen.queryByRole("button", { name: "Connect a collector" })).toBeNull();
    expect(sent.some((s) => s.path.includes("collector-joining"))).toBe(false);
  });

  test("the start page tells that one waits", async () => {
    on("GET /collector-joining", joining({ requests: [asks] }));
    await open("/");
    expect(await screen.findByText(/A collector waits for approval/)).toBeInTheDocument();
  });
});
