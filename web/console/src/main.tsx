import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./app/App";
import { createSession } from "./app/model/createSession";
import { PreferencesStore } from "./app/model/PreferencesStore";
import "./app/styles/global.css";

const root = document.getElementById("root");
if (!root) throw new Error("#root is missing from index.html");
const preferences = new PreferencesStore();
const services = { ...createSession(window.location.search), preferences };
const mount = root;
// The first render waits for the stored or detected language (one hashed chunk
// of this origin; en is in this bundle), so no key or English text flashes; at
// most START_TIMEOUT_MS, then it starts in English and switches when the
// language arrives. Until then #root shows the static placeholder of index.html.
void preferences.start().then(() => {
  createRoot(mount).render(
    <StrictMode>
      <App services={services} />
    </StrictMode>,
  );
});
