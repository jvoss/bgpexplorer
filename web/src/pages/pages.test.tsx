import { screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { open } from "../test/page";
import { on } from "../test/server";

const PAGES = [
  "/",
  "/reach?address=20.0.0.1",
  "/search?q=within:20.0.0.0/8",
  "/changes",
  "/vrfs",
  "/vrfs/1",
  "/route-targets",
  "/network",
  "/network/ams-edge1",
  "/collectors",
  "/egress",
  "/as-names",
  "/communities",
  "/insights/prefixes",
  "/insights/neighbors",
  "/insights/what-if?router=ams-edge1",
  "/insights/peering",
  "/analytics",
  "/anomalies",
  "/monitors",
  "/monitors/1",
  "/monitors/4",
  "/alerts",
  "/settings",
  "/reference",
  "/admin/people",
  "/admin/groups",
  "/admin/rules",
  "/admin/keys",
  "/admin/sources",
  "/admin/netbox",
  "/admin/audit",
  "/admin/server",
];

test.each(PAGES)("%s opens without a complaint", async (url) => {
  on("GET /openapi.json", {
    paths: {
      "/x": {
        get: { summary: "Look", tags: ["Routes"], parameters: [{ name: "q", in: "query", required: true }] },
        post: {},
      },
    },
  });
  const complaints = vi.spyOn(console, "error");
  await open(url);
  expect(screen.getByRole("main")).not.toHaveTextContent(/could not|does not exist|nothing recorded/i);
  expect(complaints.mock.calls.map((c) => String(c[0]).slice(0, 300))).toEqual([]);
});
