import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import { watchRings } from "./rings";

test("rings are for those who move with Tab, not for those who click", async () => {
  const user = userEvent.setup();
  const root = document.documentElement;
  const stop = watchRings(root);
  await user.click(document.body);
  expect(root).toHaveAttribute("data-pointer");
  // Any other key, such as Shift for a picture of the screen, says nothing about how somebody moves.
  await user.keyboard("{Shift}{ArrowDown}");
  expect(root).toHaveAttribute("data-pointer");
  await user.tab();
  expect(root).not.toHaveAttribute("data-pointer");
  stop();
  await user.click(document.body);
  expect(root).not.toHaveAttribute("data-pointer");
});
