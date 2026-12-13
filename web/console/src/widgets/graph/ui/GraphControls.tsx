import { useEffect, useId, useState, type KeyboardEvent } from "react";
import { observer } from "mobx-react-lite";
import { useI18n } from "@/shared/i18n";
import { Button, describedBy, Field, InlineError, Input, Select } from "@/shared/ui";
import { saveBlob } from "@/shared/lib";
import { exportFileName } from "../lib/download";
import { MAX_DEPTH } from "../model/graphModel";
import { SEARCH_URL_DEBOUNCE_MS, type GraphStore } from "../model/GraphStore";
import { KindLabel, projectName } from "./NodeDetails";

export interface GraphControlsProps {
  store: GraphStore;
  /** Applies a change to the store, then writes the filters into the URL. */
  write: (apply: () => void) => void;
  /** Writes the current filters into the URL (the search does so once typing pauses). */
  commit: () => void;
  /** The canvas is shown (layout and PNG controls apply). */
  canvas: boolean;
  phone: boolean;
}

/** Element id of the filter form; the truncation banner points at it. */
export const GRAPH_FILTERS_ID = "graph-filters";

export const GraphControls = observer(function GraphControls({ store, write, commit, canvas, phone }: GraphControlsProps) {
  const { t } = useI18n();
  const id = useId();
  const { query } = store;
  const model = store.model;
  const kinds = store.options.kinds;
  const checked = (kind: string) => query.kinds.length === 0 || query.kinds.includes(kind);
  const checkedCount = kinds.filter(checked).length;
  const projects = model?.projects ?? [];
  const matches = store.matches;
  const [exportError, setExportError] = useState<string | null>(null);
  const searching = query.q.trim() !== "";
  // The match count is announced once typing pauses, not on every keystroke.
  const [announced, setAnnounced] = useState("");
  const matchText = searching ? t("graph.filters.matches", { count: matches.length }) : "";
  useEffect(() => {
    const timer = setTimeout(() => setAnnounced(matchText), SEARCH_URL_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [matchText]);
  const dateErrors = store.dateErrors;
  const dateError = (problem: typeof dateErrors.since) => (problem === null ? undefined : t(`graph.filters.date.${problem}`));

  const onSearchKey = (event: KeyboardEvent<HTMLInputElement>) => {
    const first = matches[0];
    if (event.key === "Enter" && first) {
      event.preventDefault();
      store.focus(first.index);
    }
  };
  const exportPng = async () => {
    setExportError(null);
    try {
      const blob = await (store.view?.toPng() ?? Promise.reject(new Error("no canvas")));
      saveBlob(blob, exportFileName(store.scope, "png"));
    } catch {
      setExportError(t("graph.export.pngFailed"));
    }
  };
  const exportJson = () => {
    const raw = store.graph.value?.raw;
    if (raw === undefined) return;
    saveBlob(new Blob([raw], { type: "application/json" }), exportFileName(store.scope, "json"));
  };

  return (
    <form id={GRAPH_FILTERS_ID} className="graph-controls" role="search" aria-label={t("graph.filters.label")}
      data-testid="graph-filters" tabIndex={-1} onSubmit={(event) => event.preventDefault()}>
      <fieldset className="graph-kinds" data-testid="graph-kinds">
        <legend>{t("graph.filters.kinds")}</legend>
        {kinds.map((kind) => (
          <label key={kind} className="graph-check">
            <input type="checkbox" checked={checked(kind)} disabled={checked(kind) && checkedCount === 1}
              data-testid={`graph-kind-${kind}-checkbox`} onChange={() => write(() => store.toggleKind(kind))} />
            <KindLabel kind={kind} />
          </label>
        ))}
      </fieldset>
      <div className="graph-control-row">
        <Field id={`${id}-project`} label={t("graph.filters.project")}>
          <Select id={`${id}-project`} value={query.project} data-testid="graph-project-select"
            onChange={(event) => write(() => store.setProject(event.target.value))}>
            <option value="">{t("graph.filters.allProjects")}</option>
            {projects.map((project) => <option key={project} value={project}>{projectName(store, project)}</option>)}
            {query.project && !projects.includes(query.project) && <option value={query.project}>{query.project}</option>}
          </Select>
        </Field>
        <Field id={`${id}-since`} label={t("graph.filters.since")} error={dateError(dateErrors.since)}>
          <Input id={`${id}-since`} type="date" value={query.since} max={query.until || undefined} data-testid="graph-since-input"
            aria-invalid={dateErrors.since !== null || undefined} aria-describedby={describedBy(`${id}-since`, false, dateErrors.since !== null)}
            onChange={(event) => write(() => store.setSince(event.target.value))} />
        </Field>
        <Field id={`${id}-until`} label={t("graph.filters.until")} error={dateError(dateErrors.until)}>
          <Input id={`${id}-until`} type="date" value={query.until} min={query.since || undefined} data-testid="graph-until-input"
            aria-invalid={dateErrors.until !== null || undefined} aria-describedby={describedBy(`${id}-until`, false, dateErrors.until !== null)}
            onChange={(event) => write(() => store.setUntil(event.target.value))} />
        </Field>
        <Field id={`${id}-depth`} label={t("graph.filters.depth")} hint={t("graph.filters.depthHint")}>
          <Select id={`${id}-depth`} value={String(query.depth)} data-testid="graph-depth-select"
            aria-describedby={`${id}-depth-hint`} onChange={(event) => write(() => store.setDepth(Number(event.target.value)))}>
            <option value="0">{t("graph.filters.depthOff")}</option>
            {Array.from({ length: MAX_DEPTH }, (_, index) => index + 1).map((depth) => (
              <option key={depth} value={String(depth)}>{t("graph.filters.depthValue", { depth })}</option>
            ))}
          </Select>
        </Field>
      </div>
      <div className="graph-control-row graph-search">
        <Field id={`${id}-search`} label={t("graph.filters.search")} className="graph-search-field">
          <Input id={`${id}-search`} type="search" value={query.q} autoComplete="off" data-testid="graph-search-input"
            placeholder={t("graph.filters.searchPlaceholder")} aria-controls={`${id}-results`}
            onKeyDown={onSearchKey} onChange={(event) => store.setSearch(event.target.value, commit)} />
        </Field>
        <p className="sr-only" role="status" data-testid="graph-search-status">{announced}</p>
        {/* Always present, so the input's aria-controls resolves; empty and hidden without a query. */}
        <div id={`${id}-results`} className="graph-search-results" data-testid="graph-search-results" hidden={!searching}>
          {searching && <>
            <p className="muted">{matchText}</p>
            {matches.length > 1 && (
              <ul>
                {matches.map((node) => (
                  <li key={node.id}>
                    <Button variant="link" onClick={() => store.focus(node.index)} data-testid="graph-search-result-btn">{node.label}</Button>
                    {" "}<KindLabel kind={node.kind} />
                  </li>
                ))}
              </ul>
            )}
            {matches.length === 1 && matches[0] && (
              <Button variant="secondary" onClick={() => matches[0] && store.focus(matches[0].index)} data-testid="graph-search-result-btn">
                {t("graph.filters.showHit", { label: matches[0].label })}
              </Button>
            )}
          </>}
        </div>
      </div>
      <div className="graph-control-row graph-toggles">
        <label className="graph-check">
          <input type="checkbox" checked={store.communityColoring} data-testid="graph-community-checkbox"
            onChange={(event) => store.setCommunityColoring(event.target.checked)} />
          {t("graph.filters.communities")}
        </label>
        <label className="graph-check">
          <input type="checkbox" checked={store.listView} data-testid="graph-list-view-checkbox"
            onChange={(event) => store.setListView(event.target.checked)} />
          {t("graph.filters.listView")}
        </label>
        {phone && (
          <label className="graph-check">
            <input type="checkbox" checked={store.graphOnPhone} data-testid="graph-show-graph-checkbox"
              onChange={(event) => store.setGraphOnPhone(event.target.checked)} />
            {t("graph.filters.showGraph")}
          </label>
        )}
        {canvas && (
          <>
            <Button onClick={store.toggleFreeze} disabled={store.renderer !== "ready" || store.layout === "failed"} data-testid="graph-freeze-btn"
              aria-pressed={store.layout === "frozen"}>
              {store.layout === "running" ? t("graph.layout.freeze") : t("graph.layout.resume")}
            </Button>
            <Button onClick={() => store.view?.fit()} disabled={store.renderer !== "ready"} data-testid="graph-fit-btn">
              {t("graph.layout.fit")}
            </Button>
            <Button onClick={() => void exportPng()} disabled={store.renderer !== "ready"} data-testid="graph-export-png-btn">
              {t("graph.export.png")}
            </Button>
          </>
        )}
        <Button onClick={exportJson} disabled={!store.graph.value} data-testid="graph-export-json-btn">{t("graph.export.json")}</Button>
        <span className="muted graph-layout-status" role="status" data-testid="graph-layout-status">
          {canvas ? t(`graph.layout.status.${store.layout}`) : ""}
        </span>
      </div>
      {exportError && <InlineError data-testid="graph-export-error">{exportError}</InlineError>}
    </form>
  );
});
