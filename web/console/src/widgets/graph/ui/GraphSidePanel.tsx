import { useEffect, useId, useLayoutEffect, useRef, type KeyboardEvent } from "react";
import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { restoreFocusIfConnected, useBreakpoint } from "@/shared/lib";
import { Button } from "@/shared/ui";
import type { GraphStore } from "../model/GraphStore";
import { GRAPH_FILTERS_ID } from "./GraphControls";
import { NodeDetails } from "./NodeDetails";

/**
 * The selected node beside the canvas.
 *
 * - Wider screens: a labelled, non-modal region next to the graph (the graph
 *   stays usable). Escape closes it only while focus is inside the panel, so
 *   it never steals Escape from a dialog or another control.
 * - Phones: a modal dialog (the native `<dialog>` the shared dialogs use:
 *   focus kept inside, Escape closes, the page behind is inert).
 *
 * On close, focus returns to where it was before the panel took it; after a
 * click on the canvas (nothing was focused) it goes to the graph canvas, or
 * to the filters when no canvas is shown, and is never lost.
 */
export const GraphSidePanel = observer(function GraphSidePanel({ store }: { store: GraphStore }) {
  const node = store.selectedNode;
  const phone = useBreakpoint() === "phone";
  const returnTo = useRef<HTMLElement | null>(null);
  const open = node !== null;
  // A layout effect: it runs before the details move focus to their title (a passive effect).
  useLayoutEffect(() => {
    if (!open) return undefined;
    returnTo.current = returnTarget();
    return () => {
      const target = returnTo.current;
      returnTo.current = null;
      restoreFocusIfConnected(target);
    };
  }, [open]);
  if (!node) return null;
  return phone ? <PhonePanel store={store} /> : <DesktopPanel store={store} />;
});

function returnTarget(): HTMLElement | null {
  const active = document.activeElement;
  if (active instanceof HTMLElement && active !== document.body) return active;
  return document.querySelector<HTMLElement>(".graph-canvas") ?? document.getElementById(GRAPH_FILTERS_ID);
}

const DesktopPanel = observer(function DesktopPanel({ store }: { store: GraphStore }) {
  const titleId = useId();
  const node = store.selectedNode;
  if (!node) return null;
  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key !== "Escape" || event.defaultPrevented) return;
    event.preventDefault();
    store.select(null);
  };
  return (
    <section className="graph-side-panel" role="region" aria-labelledby={titleId} data-testid="graph-side-panel" onKeyDown={onKeyDown}>
      <PanelBar store={store} />
      <NodeDetails store={store} node={node} autoFocus titleId={titleId} />
    </section>
  );
});

const PhonePanel = observer(function PhonePanel({ store }: { store: GraphStore }) {
  const titleId = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const node = store.selectedNode;
  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open && typeof element.showModal === "function") element.showModal();
    // The details focus their title before the dialog opens (child effects run first); focus it again inside the open dialog.
    element?.querySelector<HTMLElement>(`[id="${CSS.escape(titleId)}"]`)?.focus();
    return () => {
      if (element?.open) element.close();
    };
  }, [titleId]);
  if (!node) return null;
  return (
    <dialog ref={dialog} className="dialog dialog-fullscreen graph-side-dialog" aria-labelledby={titleId} aria-modal="true"
      data-testid="graph-side-panel"
      onCancel={(event) => {
        event.preventDefault();
        store.select(null);
      }}>
      <div className="dialog-body">
        <PanelBar store={store} />
        <NodeDetails store={store} node={node} autoFocus titleId={titleId} />
      </div>
    </dialog>
  );
});

const PanelBar = observer(function PanelBar({ store }: { store: GraphStore }) {
  const { t } = useI18n();
  return (
    <div className="graph-side-panel-bar">
      <Button variant="ghost" onClick={() => store.select(null)} data-testid="graph-side-panel-close-btn">
        {t("graph.panel.close")}
      </Button>
    </div>
  );
});
