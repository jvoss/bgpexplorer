import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import { as, fill, open, press } from "../test/page";
import { on } from "../test/server";
import { write } from "./LookupForm";

test("a form is written as a search", () => {
  const none = { destination: "", table: "", location: "", router: "" };
  expect(write({ destination: "10.1.2.3", table: "vrf:a b", location: "Berlin", router: "" })).toBe(
    'vrf:"a b" location:Berlin 10.1.2.3',
  );
  expect(write({ ...none, table: "table:global", router: "pe1" })).toBe("table:global router:pe1");
  expect(write(none)).toBe("");
});

describe("the lookup form", () => {
  const form = async () => {
    const opened = await open("/");
    await press(opened.user, "Build a lookup");
    return opened;
  };
  test("goes where the search would lead", async () => {
    const { user, url } = await form();
    await press(user, "Look it up");
    expect(screen.getByText("Fill in at least one field.")).toBeInTheDocument();
    await fill(user, "Destination", "10.1.2.3");
    await fill(user, "Routing table", "ACME");
    await fill(user, "Location", "Berlin");
    await press(user, "Look it up");
    await waitFor(() => expect(url()).toMatch(/^\/reach\?/));
    expect(Object.fromEntries(new URLSearchParams(url().split("?")[1]))).toEqual({
      address: "10.1.2.3",
      vrf: "ACME",
      location: "Berlin",
    });
  });
  test("takes a list for less than one destination, and a moment", async () => {
    const { user, url } = await form();
    await fill(user, "Location", "Berlin");
    await user.type(screen.getByLabelText("Moment, UTC"), "2026-01-02T03:04");
    await press(user, "Look it up");
    await waitFor(() => expect(url()).toBe("/search?q=location%3ABerlin&at=2026-01-02T03%3A04%3A00.000Z"));
  });
  test("knows the global table and completes names", async () => {
    on("GET /search/suggestions", (s: { query: URLSearchParams }) => ({
      items: s.query.get("q") === "vrf:AC" ? [{ kind: "vrf", term: "vrf:ACME", name: "ACME", hint: "" }] : [],
    }));
    const { user, url, page } = await form();
    await fill(user, "Routing table", "AC");
    await waitFor(() => expect(page.container.querySelector('datalist option[value="ACME"]')).not.toBeNull());
    await fill(user, "Routing table", "Global");
    await fill(user, "Router", "pe1");
    await press(user, "Look it up");
    await waitFor(() => expect(url()).toBe("/search?q=table%3Aglobal+router%3Ape1"));
  });
  test("offers only what somebody may use", async () => {
    as("guest", { global: true, vrfs: ["RED"] });
    const { user, url } = await form();
    const fields = within(screen.getByRole("form", { name: "Build a lookup" }));
    expect(fields.getByLabelText("Destination")).toBeInTheDocument();
    for (const f of ["Location", "Router", "Moment, UTC"]) expect(fields.queryByLabelText(f)).toBeNull();
    await user.selectOptions(fields.getByLabelText("Routing table"), "RED");
    await press(user, "Look it up");
    expect(screen.getByText("Fill in a destination.")).toBeInTheDocument();
    await fill(user, "Destination", "10.0.0.1");
    await press(user, "Look it up");
    await waitFor(() => expect(url()).toMatch(/^\/reach\?/));
    expect(url()).toContain("address=10.0.0.1");
    expect(url()).toContain("vrf=RED");
  });
});
