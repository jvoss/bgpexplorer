import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "@fontsource-variable/mona-sans/wdth.css";
import "@fontsource-variable/jetbrains-mono";
import "./styles.css";
import { App, makeClient } from "./App";
import { startAppearance } from "./lib/appearance";
import { watchRings } from "./lib/rings";
import { apply, remembered } from "./lib/theme";
import { makeRouter } from "./router";

startAppearance();
watchRings(document.documentElement);
apply(remembered());

const el = document.getElementById("root");
if (el !== null) {
  createRoot(el).render(
    <StrictMode>
      <App router={makeRouter()} client={makeClient()} />
    </StrictMode>,
  );
}
