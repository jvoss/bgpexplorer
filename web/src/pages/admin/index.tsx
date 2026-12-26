import { Link, useParams } from "@tanstack/react-router";
import type { ComponentType } from "react";
import { useCan } from "../../lib/session";
import { Empty } from "../../ui/base";
import { Audit } from "./Audit";
import { Groups } from "./Groups";
import { Keys } from "./Keys";
import { NetBox } from "./NetBox";
import { OutsideSources } from "./OutsideSources";
import { People } from "./People";
import { AccessRules } from "./Rules";
import { ServerSettings } from "./ServerSettings";
import { Theme } from "./Theme";

const PARTS: Record<string, [name: string, page: ComponentType]> = {
  people: ["People", People],
  groups: ["Groups", Groups],
  rules: ["Access rules", AccessRules],
  keys: ["API keys", Keys],
  sources: ["Outside sources", OutsideSources],
  netbox: ["NetBox", NetBox],
  theme: ["Theme", Theme],
  server: ["Server settings", ServerSettings],
  audit: ["Audit log", Audit],
};

/** Everything that concerns the whole site rather than one person. */
export function Administration() {
  const { part } = useParams({ from: "/admin/$part" });
  const admin = useCan("admin");
  const Page = PARTS[part]?.[1];
  if (!admin) {
    return (
      <Empty title="This is for administrators">
        <p>Ask one of them if you need something changed for the whole site.</p>
      </Empty>
    );
  }
  return (
    <>
      <div className="head">
        <h1>Administration</h1>
      </div>
      <nav className="tabs" aria-label="Administration">
        {Object.entries(PARTS).map(([key, [name]]) => (
          <Link key={key} to="/admin/$part" params={{ part: key }} activeProps={{ "aria-current": "page" }}>
            {name}
          </Link>
        ))}
      </nav>
      {Page === undefined ? <Empty title="This page does not exist" /> : <Page />}
    </>
  );
}
