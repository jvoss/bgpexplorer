import { expect } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryHistory } from "@tanstack/react-router";
import { App, makeClient } from "../App";
import type { Me } from "../lib/api";
import { makeRouter } from "../router";
import { on } from "./server";

type User = ReturnType<typeof userEvent.setup>;

/** Signs somebody in, instead of the administrator of the recording. */
export function as(role: Me["role"], limits?: Partial<NonNullable<Me["limits"]>>, operations: string[] = []): void {
  on("GET /auth/me", {
    name: role === "guest" ? "" : "ada",
    role,
    via: role === "guest" ? "guest" : "session",
    ...(limits !== undefined && {
      limits: { global: false, vrfs: [], search: false, history: false, communities: false, rate: false, ...limits },
      operations,
    }),
  });
}

/** Opens a page of the whole site, as a browser would, and waits until it has loaded. */
export async function open(url: string) {
  cleanup(); // A test can go from page to page.
  const router = makeRouter();
  router.update({ ...router.options, history: createMemoryHistory({ initialEntries: [url] }) });
  const user = userEvent.setup();
  const page = render(<App router={router} client={makeClient()} />);
  await screen.findByRole("main");
  await waitFor(() => expect(page.container.querySelector("[aria-busy=true], .loading")).toBeNull(), { timeout: 5000 });
  return { user, router, page, url: () => router.state.location.href };
}

/** Replaces what a field holds. */
export async function fill(user: User, label: string | RegExp, value: string) {
  const field = within(top()).getByLabelText(label);
  await user.clear(field);
  if (value !== "") await user.type(field, value.replaceAll("[", "[["));
}

/** The open dialog, or else the page. */
export const top = (): HTMLElement => screen.queryAllByRole("dialog").at(-1) ?? document.body;

export const press = (user: User, name: string | RegExp, n = 0) => {
  const button = within(top()).getAllByRole("button", { name })[n];
  if (button === undefined) throw new Error(`no button ${String(name)}`);
  return user.click(button);
};

/** Waits until the dialog has gone, which it does only when the server agreed. */
export const closed = () => waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

/** Presses a button in the row of a table that holds some text. */
export async function pressIn(user: User, row: string | RegExp, name: string) {
  const text = await waitFor(() => {
    const found = screen
      .getAllByRole("row")
      .find((r) => (typeof row === "string" ? r.textContent.includes(row) : row.test(r.textContent)));
    if (found === undefined) throw new Error(`no row with ${String(row)}`);
    return found;
  });
  await user.click(within(text).getByRole("button", { name }));
}

export const choose = (user: User, label: string, option: string) =>
  user.selectOptions(within(top()).getByLabelText(label), option);

export const tick = (user: User, label: string | RegExp) => user.click(within(top()).getByLabelText(label));
