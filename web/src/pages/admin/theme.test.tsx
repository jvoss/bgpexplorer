import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, test } from "vitest";
import { DEFAULT, PRESETS, type Theme } from "../../lib/theme";
import { as, fill, open, press } from "../../test/page";
import { FakeStream, last, on, refuse, sent } from "../../test/server";
import { some } from "../../test/some";

const preset = (name: string): Theme => some(PRESETS.find((p) => p.name === name)).colors;
const hex = (name: string) => screen.getByLabelText(name, { selector: "input:not([type=color])" });
const picker = (name: string) => screen.getByLabelText(`Pick ${name.toLowerCase()}`);
const preview = () => screen.getByRole("region", { name: "Preview" });
const sample = () => some(preview().querySelector<HTMLElement>(".themed"));
const page = () => open("/admin/theme");

describe("the theme", () => {
  test("starts from one of five that are ready", async () => {
    const { user } = await page();
    const ready = within(screen.getByRole("group", { name: "Prebuilt themes" })).getAllByRole("button");
    expect(ready.map((b) => b.textContent)).toEqual(["Ink", "Steel", "Petrol", "Night desk", "High contrast"]);
    expect(ready[0]).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("button", { name: "Save theme" })).toBeDisabled();
    await press(user, "Petrol");
    expect(hex("Primary")).toHaveValue(preset("Petrol").light.primary);
    expect(sample().style.getPropertyValue("--primary")).toContain(preset("Petrol").light.primary);
    expect(document.documentElement.style.getPropertyValue("--primary")).toBe("");
    expect(within(preview()).getByText("Sample routes, not from your network")).toBeInTheDocument();
  });
  test("has eight colors for light and for dark", async () => {
    const { user } = await page();
    expect(document.querySelectorAll("input[type=color]")).toHaveLength(8);
    await fill(user, "Accent", "#0A7B55");
    expect(picker("Accent")).toHaveValue("#0a7b55");
    fireEvent.change(picker("Accent"), { target: { value: "#123456" } });
    expect(hex("Accent")).toHaveValue("#123456");
    await press(user, /^Dark/);
    expect(hex("Accent")).toHaveValue(DEFAULT.colors.dark.accent);
    expect(sample().style.colorScheme).toBe("dark");
    await press(user, /^Light/);
    expect(hex("Accent")).toHaveValue("#123456");
  });
  test("needs whole colors", async () => {
    const { user } = await page();
    await fill(user, "Accent", "#12345");
    expect(screen.getByText("Write six digits, such as #1D4F91.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save theme" })).toBeDisabled();
    await press(user, /^Dark/);
    expect(screen.getByRole("button", { name: "Save theme" })).toBeDisabled();
    expect(screen.getByRole("button", { name: /^Light/ })).toHaveTextContent("Light, look here");
  });
  test("warns of words that are hard to read, and does not forbid them", async () => {
    const { user } = await page();
    await fill(user, "Warning", "#D9A21B");
    expect(screen.getByText(/^Hard to read: Warning on its tint/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save theme" })).toBeEnabled();
    await press(user, /^Use #/);
    expect(screen.queryByText(/^Hard to read/)).toBeNull();
    expect(hex("Warning")).not.toHaveValue("#D9A21B");
  });
  test("is saved for everyone", async () => {
    const { user } = await page();
    await press(user, "Petrol");
    on("PUT /theme", { colors: preset("Petrol") });
    on("GET /theme", { colors: preset("Petrol") });
    await press(user, "Save theme");
    expect(await screen.findByText("Saved. Everyone sees it now.")).toBeInTheDocument();
    expect(last("PUT").body).toEqual({ colors: preset("Petrol") });
    await waitFor(() => expect(document.documentElement.style.getPropertyValue("--primary")).not.toBe(""));
    await press(user, "Reset to default");
    expect(hex("Primary")).toHaveValue(DEFAULT.colors.light.primary);
    on("PUT /theme", {});
    on("GET /theme", {});
    await press(user, "Save theme");
    await waitFor(() => expect(last("PUT").body).toEqual({}));
    await waitFor(() => expect(document.documentElement.style.getPropertyValue("--primary")).toBe(""));
  });
  test("goes back to what is saved", async () => {
    on("GET /theme", { colors: preset("Steel") });
    const { user } = await page();
    await press(user, "High contrast");
    await press(user, "Cancel");
    expect(hex("Primary")).toHaveValue(preset("Steel").light.primary);
    expect(sent.some((s) => s.method === "PUT")).toBe(false);
    on("PUT /theme", refuse(500, "Broken."));
    await press(user, "Petrol");
    await press(user, "Save theme");
    expect(await screen.findByText(/Broken/)).toBeInTheDocument();
    expect(hex("Primary")).toHaveValue(preset("Petrol").light.primary);
  });
  test("keeps the edits when somebody else saves", async () => {
    const { user } = await page();
    await press(user, "Petrol");
    on("GET /theme", { colors: preset("Steel") });
    act(() => FakeStream.all.at(-1)?.send({ topics: ["theme"], routes: 0 }));
    expect(await screen.findByText(/Somebody else saved a theme meanwhile./)).toBeInTheDocument();
    expect(hex("Primary")).toHaveValue(preset("Petrol").light.primary);
  });
  test("keeps what is changed while a theme is being saved", async () => {
    let answer: (v: unknown) => void = () => undefined;
    on("PUT /theme", () => new Promise((r) => (answer = r)));
    const { user } = await page();
    await press(user, "Petrol");
    await press(user, "Save theme");
    await waitFor(() => expect(last("PUT").body).toEqual({ colors: preset("Petrol") }));
    await press(user, "High contrast");
    on("GET /theme", { colors: preset("Petrol") });
    act(() => answer({ colors: preset("Petrol") }));
    await waitFor(() => expect(document.documentElement.style.getPropertyValue("--primary")).not.toBe(""));
    expect(hex("Primary")).toHaveValue(preset("High contrast").light.primary);
    expect(screen.queryByText(/Somebody else saved/)).toBeNull();
  });
  test("is not for operators", async () => {
    as("operator");
    await page();
    expect(screen.queryByText("Prebuilt themes")).toBeNull();
    expect(screen.getByText("This is for administrators")).toBeInTheDocument();
  });
});
