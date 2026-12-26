import { build, type Rolldown } from "vite";
import { expect, test } from "vitest";

// For older browsers the build replaces light-dark() by rules that follow the
// system only. Then choosing light or dark changes nothing.
test("the built stylesheet leaves the choice between light and dark to the page", async () => {
  const made = (await build({
    logLevel: "silent",
    build: { write: false, rolldownOptions: { input: "src/styles.css" } },
  })) as Rolldown.RolldownOutput;
  const css = made.output
    .map((o) => (o.type === "asset" && o.fileName.endsWith(".css") ? String(o.source) : ""))
    .join("");
  expect(css).toContain("light-dark(");
  expect(css).not.toContain("--lightningcss-");
}, 60_000);
