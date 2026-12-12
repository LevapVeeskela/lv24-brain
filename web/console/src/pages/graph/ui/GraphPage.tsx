import { useEffect } from "react";
import { observer } from "mobx-react-lite";
import { useSearchParams } from "react-router";
import { useApi } from "@/shared/api";
import { routeById } from "@/shared/config";
import { useI18n } from "@/shared/i18n";
import { usePageStore } from "@/shared/lib";
import { PageHeader } from "@/shared/ui";
import { GraphStore, GraphWidget, MINE_KINDS, paramsFromQuery, queryFromParams, type GraphQuery } from "@/widgets/graph";

const ROOT = routeById("graph").testId;

/** The member's own graph: scope `me`, at most 5,000 nodes. A scope in the URL is ignored. */
export const GraphPage = observer(function GraphPage() {
  const api = useApi();
  const [params, setParams] = useSearchParams();
  const { t } = useI18n();
  const store = usePageStore(() => new GraphStore(api, { ...queryFromParams(params), scope: "" }, { defaultScope: "me", kinds: MINE_KINDS }));
  const search = params.toString();
  // Back, forward or a pasted link changed the query: the store takes it.
  useEffect(() => store.syncFrom({ ...queryFromParams(new URLSearchParams(search)), scope: "" }), [store, search]);
  const write = (query: GraphQuery) => setParams(paramsFromQuery(query), { replace: true });
  return (
    <div className="page" data-testid={ROOT}>
      <PageHeader title={t("graph.mine.title")} description={t("graph.mine.description")} />
      <GraphWidget store={store} onQueryChange={write} />
    </div>
  );
});
