import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "@fontsource-variable/mona-sans/wdth.css";
import "@fontsource-variable/jetbrains-mono";
import "./styles.css";
import { App, makeClient } from "./App";
import { makeRouter } from "./router";

const el = document.getElementById("root");
if (el !== null) {
  createRoot(el).render(
    <StrictMode>
      <App router={makeRouter()} client={makeClient()} />
    </StrictMode>,
  );
}
