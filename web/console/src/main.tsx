import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./app/App";
import { createSession } from "./app/model/createSession";
import { PreferencesStore } from "./app/model/PreferencesStore";
import "./app/styles/global.css";

const root = document.getElementById("root");
if (!root) throw new Error("#root is missing from index.html");
const services = {
  session: createSession(window.location.search),
  preferences: new PreferencesStore(),
  devStub: import.meta.env.DEV,
};
createRoot(root).render(
  <StrictMode>
    <App services={services} />
  </StrictMode>,
);
