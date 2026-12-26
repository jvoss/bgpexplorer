import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import type { Me } from "../lib/api";
import { media } from "../test/media";
import { as, open, press } from "../test/page";
import { on } from "../test/server";
import { some } from "../test/some";

const menu = () => screen.getByRole("navigation", { name: "Sections" });
const headings = () =>
  within(menu())
    .getAllByRole("heading")
    .map((h) => h.textContent);
const links = () =>
  within(menu())
    .getAllByRole("link")
    .map((a) => [a.textContent.replace(/\d.*$/, ""), a.getAttribute("href")]);
const box = () => screen.getByRole("combobox", { name: "Search routes" });
const someone = (more: Partial<Me>) => on("GET /auth/me", { name: "ada", role: "viewer", via: "session", ...more });

describe("the menu", () => {
  test("has every page under a heading", async () => {
    await open("/settings");
    expect(headings()).toEqual(["Routes", "Catalog", "Network", "Watch", "Analyze", "System"]);
    expect(links()).toEqual([
      ["Search", "/"],
      ["Changes", "/changes"],
      ["VRFs", "/vrfs"],
      ["Route targets", "/route-targets"],
      ["AS names", "/as-names"],
      ["Communities", "/communities"],
      ["Routers", "/network"],
      ["Collectors", "/collectors"],
      ["Egress", "/egress"],
      ["Anomalies", "/anomalies"],
      ["Monitors", "/monitors"],
      ["Alerts", "/alerts"],
      ["Analytics", "/analytics"],
      ["Insights", "/insights/prefixes"],
      ["API reference", "/reference"],
      ["Administration", "/admin/people"],
    ]);
  });
  test("marks where a search leads as Search", async () => {
    await open("/search?q=AS174");
    expect(within(menu()).getByRole("link", { name: "Search" })).toHaveAttribute("aria-current", "page");
  });
  test("shows guests what is open to them", async () => {
    as("guest", { global: true });
    await open("/");
    expect(headings()).toEqual(["Routes", "System"]);
    expect(links()).toEqual([
      ["Search", "/"],
      ["API reference", "/reference"],
    ]);
    expect(screen.getByRole("button", { name: "Sign in" })).toBeInTheDocument();
  });
});

describe("the account", () => {
  const entries = () => screen.getAllByRole("menuitem").map((m) => m.textContent);
  test("opens a menu that the keyboard can use", async () => {
    someone({});
    const { user, url } = await open("/vrfs");
    const button = screen.getByRole("button", { name: "ada, Viewer" });
    await user.click(button);
    expect(entries()).toEqual(["Password and API keys", "Sign out"]);
    expect(screen.getAllByRole("menuitem")[0]).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getAllByRole("menuitem")[1]).toHaveFocus();
    await user.keyboard("{ArrowDown}");
    expect(screen.getAllByRole("menuitem")[0]).toHaveFocus();
    await user.keyboard("{End}{Home}{ArrowUp}{Escape}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(button).toHaveFocus();
    await user.click(button);
    await user.click(screen.getByRole("heading", { level: 1 }));
    expect(screen.queryByRole("menu")).toBeNull();
    await user.click(button);
    await user.click(screen.getByRole("menuitem", { name: "Password and API keys" }));
    await waitFor(() => expect(url()).toBe("/settings"));
  });
  test("of an identity provider has no password here", async () => {
    someone({ via: "sso" });
    const { user } = await open("/settings");
    await user.click(screen.getByRole("button", { name: "ada, Viewer" }));
    expect(entries()).toEqual(["Account and API keys", "Sign out"]);
  });
  test("of a key cannot be signed out", async () => {
    someone({ via: "key" });
    const { user } = await open("/settings");
    await user.click(screen.getByRole("button", { name: "ada, Viewer" }));
    expect(entries()).toEqual(["Account and API keys"]);
  });
});

describe("the key of the search", () => {
  test("is a slash", async () => {
    const { user } = await open("/vrfs");
    expect(box()).toHaveAttribute("aria-keyshortcuts", "/ Meta+K Control+K");
    expect(document.querySelector(".search kbd")).toHaveAttribute("aria-hidden", "true");
    await user.keyboard("/");
    expect(box()).toHaveFocus();
    expect(box()).toHaveValue("");
    await user.keyboard("a/b");
    expect(box()).toHaveValue("a/b");
  });
  test("stays a character where somebody types or chooses", async () => {
    const { user } = await open("/vrfs");
    const find = screen.getByRole("searchbox");
    await user.click(find);
    await user.keyboard("a/b");
    expect(find).toHaveValue("a/b");
    const rows = document.createElement("select");
    document.body.append(rows);
    rows.focus();
    await user.keyboard("/");
    expect(rows).toHaveFocus();
    rows.remove();
  });
  test("works after ticking a box", async () => {
    const { user } = await open("/network");
    await user.click(screen.getByLabelText("Only problems"));
    await user.keyboard("/");
    expect(box()).toHaveFocus();
  });
  test("does nothing behind a dialog, or with another key held", async () => {
    const { user } = await open("/vrfs");
    await user.keyboard("{Control>}/{/Control}{Alt>}/{/Alt}");
    expect(box()).not.toHaveFocus();
    await press(user, "Add VRF");
    some(screen.getByRole("dialog").querySelector("button")).focus();
    await user.keyboard("/");
    expect(box()).not.toHaveFocus();
  });
});

describe("the appearance", () => {
  test("has three choices and says which is on", async () => {
    const { user } = await open("/settings");
    await press(user, "Appearance: system");
    const choices = screen.getAllByRole("menuitemradio");
    expect(choices.map((c) => c.textContent)).toEqual(["System", "Light", "Dark"]);
    expect(choices.map((c) => c.getAttribute("aria-checked"))).toEqual(["true", "false", "false"]);
    expect(screen.getByRole("menu")).toHaveTextContent(/^SystemLightDark$/);
    await user.click(some(choices[2]));
    expect(document.documentElement.style.colorScheme).toBe("dark");
    await press(user, "Appearance: dark");
    await user.click(screen.getByRole("menuitemradio", { name: "System" }));
  });
  test("moves into the menu on small screens", async () => {
    media("(max-width: 64rem)");
    await open("/settings");
    const button = screen.getByRole("button", { name: "Appearance: system" });
    expect(document.querySelector(".rail")).toContainElement(button);
  });
});

describe("the API reference", () => {
  const spec = () =>
    on("GET /openapi.json", {
      paths: {
        "/api/v1/auth/me": { get: { operationId: "me", summary: "Who you are", tags: ["You"] } },
        "/api/v1/routes/routers": { get: { operationId: "router-views", summary: "Every router", tags: ["Routes"] } },
        "/api/v1/people": { get: { operationId: "people", summary: "List people", tags: ["People"] } },
      },
    });
  const listed = () => [...document.querySelectorAll(".operations code")].map((c) => c.textContent);
  test("shows guests what they may call", async () => {
    spec();
    as("guest", { global: true }, ["me", "router-views"]);
    await open("/reference");
    expect(listed()).toEqual(["GET /api/v1/auth/me", "GET /api/v1/routes/routers"]);
    expect(screen.getByText("You need no key. Guests share a limit on requests.")).toBeInTheDocument();
    expect(screen.queryByText(/Bearer/)).toBeNull();
  });
  test("shows everybody else all of it, with the key", async () => {
    spec();
    as("viewer");
    await open("/reference");
    expect(listed()).toHaveLength(3);
    expect(screen.getByText(/Bearer/)).toBeInTheDocument();
    expect(screen.queryByText(/You need no key/)).toBeNull();
  });
});
