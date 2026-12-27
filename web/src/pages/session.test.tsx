import { act, render, screen, waitFor, within } from "@testing-library/react";
import { createMemoryHistory } from "@tanstack/react-router";
import userEvent from "@testing-library/user-event";
import { describe, expect, test, vi } from "vitest";
import { App, makeClient } from "../App";
import { askToSignIn } from "../lib/session";
import { makeRouter } from "../router";
import { as, fill, open, press } from "../test/page";
import { some } from "../test/some";
import { FakeStream, last, on, refuse, sent } from "../test/server";

const nobody = () => on("GET /auth/me", refuse(401, "Sign in."));
const site = () => {
  const router = makeRouter();
  router.update({ ...router.options, history: createMemoryHistory() });
  render(<App router={router} client={makeClient()} />);
  return userEvent.setup();
};

describe("signing in", () => {
  test("with a password", async () => {
    nobody();
    const user = site();
    await fill(user, "Username", "ada").catch(async () => {
      await screen.findByLabelText("Username");
      await fill(user, "Username", "ada");
    });
    await fill(user, "Password", "wrong");
    on("POST /auth/login", refuse(401, "no"));
    await press(user, "Sign in");
    expect(await screen.findByRole("alert")).toHaveTextContent("do not match an account");
    on("POST /auth/login", refuse(429, "Too many tries. Wait a minute."));
    await press(user, "Sign in");
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("Too many tries"));
    on("POST /auth/login", { name: "ada", role: "admin", via: "session" });
    await press(user, "Sign in");
    expect(await screen.findByRole("link", { name: "Administration" })).toBeInTheDocument();
    expect(last("POST").body).toEqual({ username: "ada", password: "wrong" });
  });
  test("only with single sign-on", async () => {
    nobody();
    on("GET /auth/options", { password: false, public: false, sso: "Example ID" });
    site();
    expect(await screen.findByRole("link", { name: "Sign in with Example ID" })).toHaveAttribute(
      "href",
      "/api/v1/auth/sso/start",
    );
    expect(screen.queryByLabelText("Password")).toBeNull();
    expect(screen.queryByRole("button", { name: /without signing in/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /account of this site/ })).toBeNull();
  });
  test("with single sign-on first, and a password on request", async () => {
    nobody();
    on("GET /auth/options", { password: true, public: false, sso: "Example ID" });
    const user = site();
    expect(await screen.findByRole("link", { name: "Sign in with Example ID" })).toBeInTheDocument();
    expect(screen.queryByLabelText("Password")).toBeNull();
    await press(user, "Use an account of this site");
    await fill(user, "Username", "ada");
    await fill(user, "Password", "wrong");
    on("POST /auth/login", refuse(401, "no"));
    await press(user, "Sign in");
    expect(await screen.findByRole("alert")).toHaveTextContent("do not match an account");
    expect(screen.getByLabelText("Password")).toBeInTheDocument();
  });
  test("offers a password at once when the provider is down", async () => {
    nobody();
    on("GET /auth/options", { password: true, public: false, sso: "Example ID" });
    askToSignIn("unavailable");
    site();
    expect(await screen.findByLabelText("Password")).toBeInTheDocument();
    askToSignIn(null);
  });
  test("says why single sign-on failed", async () => {
    nobody();
    askToSignIn("unavailable");
    site();
    expect(await screen.findByRole("alert")).toHaveTextContent("identity provider cannot be reached");
    askToSignIn(null);
  });
  test("signing out asks who it is again", async () => {
    const { user } = await open("/network");
    nobody();
    on("POST /auth/logout", undefined);
    await press(user, /, Administrator$/);
    await user.click(screen.getByRole("menuitem", { name: "Sign out" }));
    expect(await screen.findByLabelText("Password")).toBeInTheDocument();
  });
});

describe("guests", () => {
  test("land on the site and can sign in from there", async () => {
    as("guest", { global: true, search: true });
    const { user } = await open("/");
    expect(screen.queryByLabelText("Password")).toBeNull();
    expect(screen.queryByRole("link", { name: /Anomalies/ })).toBeNull();
    await press(user, "Sign in");
    expect(await screen.findByLabelText("Password")).toBeInTheDocument();
    await press(user, "Continue without signing in");
    expect(await screen.findByRole("main")).toBeInTheDocument();
  });
  test("look up an example with a click", async () => {
    as("guest", { global: true, vrfs: ["RED"] });
    const { user, router, url } = await open("/");
    await user.click(screen.getByRole("link", { name: "1.1.1.1" }));
    await waitFor(() => expect(url()).toBe("/reach?address=1.1.1.1"));
    await act(() => router.navigate({ to: "/" }));
    await user.click(await screen.findByRole("link", { name: "vrf:RED 10.1.2.3" }));
    await waitFor(() => expect(url()).toBe("/reach?address=10.1.2.3&vrf=RED"));
  });
  test("get suggestions while they type", async () => {
    as("guest", { global: true, search: true });
    on("GET /search/suggestions", (r: { query: URLSearchParams }) => ({
      items:
        r.query.get("q") === "cloud"
          ? [{ kind: "as", term: "AS13335", name: "CLOUDFLARENET, US", hint: "AS13335" }]
          : [],
    }));
    const { user } = await open("/");
    const [box] = screen.getAllByRole("combobox", { name: "Search routes" });
    if (box === undefined) throw new Error("no search box");
    await user.type(box, "cloud");
    await user.click(await screen.findByRole("option", { name: /CLOUDFLARENET/ }));
    expect(box).toHaveValue("AS13335 ");
  });
  test("are told when a page is not for them", async () => {
    as("guest", { global: true });
    const { user } = await open("/anomalies");
    expect(screen.getByText("Your access does not include this page")).toBeInTheDocument();
    await press(user, "Sign in to see more");
    expect(await screen.findByLabelText("Password")).toBeInTheDocument();
    askToSignIn(null);
  });
  test("with one VRF do not have to name it", async () => {
    as("limited", { vrfs: ["RED"] });
    await open("/reach?address=10.0.0.1");
    expect(sent.find((s) => s.path === "/routes/routers")?.query.get("vrf")).toBe("RED");
  });
  test("ask an administrator when they have an account", async () => {
    as("limited", { vrfs: ["RED"] });
    await open("/collectors");
    expect(screen.getByText(/Ask an administrator/)).toBeInTheDocument();
  });
  test("do not get buttons that would be refused", async () => {
    as("viewer");
    await open("/collectors");
    expect(screen.queryByRole("button", { name: /^(Add .*|Edit|Delete|Turn off)$/ })).toBeNull();
  });
  test("have no password here with single sign-on", async () => {
    on("GET /auth/me", {
      name: "ada",
      role: "limited",
      via: "sso",
      limits: { global: true, vrfs: ["RED"], search: true, history: true },
    });
    on("GET /auth/keys", { items: [], allowed: false, lasting_allowed: false, pause_after_days: 0 });
    await open("/settings");
    expect(screen.getByText("You see the global table, VRF RED.")).toBeInTheDocument();
    expect(screen.queryByLabelText("Current password")).toBeNull();
    expect(screen.queryByText("Your API keys")).toBeNull();
  });
});

describe("the frame around every page", () => {
  test("shows that the page is live", async () => {
    await open("/");
    const rail = within(some(screen.getByRole("navigation", { name: "Sections" }).parentElement));
    expect(rail.getByText("Live")).toBeInTheDocument();
    vi.useFakeTimers({ shouldAdvanceTime: true });
    FakeStream.all[0]?.send({ topics: ["routes", "anomalies"], routes: 500, watched: true });
    await vi.advanceTimersByTimeAsync(8_000);
    vi.useRealTimers();
    expect(sent.filter((s) => s.path === "/overview").length).toBeGreaterThan(1);
  });
  test("warns when the route database is away", async () => {
    on("GET /overview", {
      families: [],
      open_anomalies: [],
      degraded: ["routes"],
      history: {},
      collectors_online: 0,
      collectors_offline: 0,
      peers_down: 0,
      peers_up: 0,
    });
    await open("/network");
    expect(screen.getByText(/route database is not answering/)).toBeInTheDocument();
  });
  test("has a menu on small screens", async () => {
    const { user } = await open("/network");
    const menu = screen.getByRole("button", { name: "Menu" });
    await user.click(menu);
    expect(menu).toHaveAttribute("aria-expanded", "true");
    await press(user, "Close menu");
    expect(menu).toHaveAttribute("aria-expanded", "false");
    await user.click(menu);
    await user.click(screen.getByRole("link", { name: "VRFs" }));
    expect(menu).toHaveAttribute("aria-expanded", "false");
  });
  test("goes back in time and returns", async () => {
    const { user, url } = await open("/search?q=AS174");
    await press(user, "Go back in time");
    await fill(user, "Exact time, UTC", "2026-12-24T10:00:00");
    await press(user, "Go");
    await waitFor(() => expect(url()).toContain("at=2026-12-24"));
    await press(user, "Return to live");
    await waitFor(() => expect(url()).not.toContain("at="));
  });
  test("keeps the last state when the server fails, and says so", async () => {
    on("GET /routers", refuse(503, "The database is away."));
    on("GET /collectors", refuse(400, "Broken."));
    await open("/network");
    expect(await screen.findAllByText(/Broken\.|database is away/, {}, { timeout: 8000 })).not.toHaveLength(0);
  }, 15_000);
  test("an address that does not exist", async () => {
    await open("/nowhere");
    expect(screen.getByText("This page does not exist")).toBeInTheDocument();
  });
});

describe("the search box", () => {
  const box = () => screen.getByRole("combobox", { name: "Search routes" });
  const suggest = () =>
    on("GET /search/suggestions", {
      items: [
        { kind: "key", term: "vrf:", name: "vrf:", hint: "A VRF" },
        { kind: "vrf", term: "vrf:RED", name: "RED", hint: "Acme" },
      ],
    });
  test("completes with the keyboard", async () => {
    suggest();
    const { user, url } = await open("/network");
    await user.click(box());
    await user.type(box(), "10.0.0.1 vr");
    await screen.findByRole("option", { name: /RED/ });
    await user.keyboard("{ArrowDown}{ArrowUp}{ArrowUp}{Enter}");
    expect(box()).toHaveValue("10.0.0.1 vrf:RED ");
    await user.keyboard("{Escape}{Enter}");
    await waitFor(() => expect(url()).toMatch(/^\/reach\?.*vrf=RED/));
  });
  test("completes with the pointer, and closes when left", async () => {
    suggest();
    const { user } = await open("/network");
    await user.keyboard("{Control>}k{/Control}");
    expect(box()).toHaveFocus();
    await user.type(box(), "v");
    const option = await screen.findByRole("option", { name: /A VRF/ });
    await user.hover(option);
    await user.click(option);
    expect(box()).toHaveValue("vrf:");
    await user.click(screen.getByRole("heading", { level: 1 }));
    expect(box()).toHaveAttribute("aria-expanded", "false");
    await user.click(box());
    await user.keyboard("x{Escape}{ArrowDown}");
  });
  test("does nothing without a word", async () => {
    const { user, url } = await open("/");
    await press(user, "Search");
    expect(url()).toBe("/");
  });
});
