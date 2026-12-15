import { useCallback, useMemo, useState } from "react";
import type { Api } from "./api";
import { Metric } from "../yads/components/Metric/Metric";
import { SegmentedControl } from "../yads/components/SegmentedControl";
import { TreeList, type TreeListItem } from "../yads/components/TreeList";
import {
  type TrafficNode,
  type TrafficWindow,
  formatBytes,
  formatCount,
  formatRate,
  formatReason,
  useTrafficResource,
  windows,
} from "./traffic";
import { TrafficChart } from "./trafficChart";
import {
  ago,
  Badge,
  Banner,
  Heading,
  LoadingPanel,
  Skeleton,
  StatusBadge,
  Text,
  when,
} from "./ui";

const status = {
  ok: ["good", "Current"],
  "no-traffic": ["off", "No traffic"],
  stale: ["wait", "Stale"],
  unavailable: ["bad", "Unavailable"],
  loading: ["off", "Loading"],
} as const;

function TrafficStatus({ node }: { node: TrafficNode }) {
  const [tone, text] = status[node.state];
  return <StatusBadge tone={tone}>{text}</StatusBadge>;
}

function hasData(node: TrafficNode) {
  return ["ok", "no-traffic", "stale"].includes(node.state);
}

function ChartSkeleton() {
  return (
    <div className="stack">
      <Skeleton className="traffic-chart-placeholder w-full" />
      <Skeleton.Text appearance="subtle" className="max-w-40" />
    </div>
  );
}

function TrafficSkeleton() {
  return (
    <LoadingPanel label="Loading traffic…">
      <div className="traffic-columns">
        <div className="panel traffic-scope p-4">
          <Skeleton.Text size="lg" className="max-w-36" />
          {[0, 1, 2].map((n) => (
            <div key={n} className="py-2">
              <Skeleton.Text className="max-w-48" />
              <Skeleton.Text
                size="sm"
                appearance="subtle"
                className="max-w-28"
              />
            </div>
          ))}
        </div>
        <div className="panel traffic-detail">
          <Skeleton.Text size="lg" className="max-w-44" />
          <div className="traffic-totals">
            {[0, 1, 2, 3].map((n) => (
              <div key={n}>
                <Skeleton.Text size="sm" className="max-w-24" />
                <Skeleton.Text
                  size="lg"
                  appearance="subtle"
                  className="max-w-20"
                />
              </div>
            ))}
          </div>
          <ChartSkeleton />
        </div>
      </div>
    </LoadingPanel>
  );
}

export function Traffic({
  api,
  showError = true,
}: {
  api: Api;
  showError?: boolean;
}) {
  const [window, setWindow] = useState<TrafficWindow>("1h");
  const [selection, setSelection] = useState("all");
  const [visibility, setVisibility] = useState<Record<string, boolean>>({});
  const tree = useTrafficResource(
    useCallback(
      (tag, signal) => api.traffic(window, tag, signal),
      [api, window],
    ),
  );
  const nodes = tree.value?.nodes;
  const root = nodes?.find((n) => n.id === "all");
  const selected = nodes?.find((n) => n.id === selection) ?? root;
  const nodeId = selected?.id;
  const revision = tree.resumed ?? 0;
  const series = useTrafficResource(
    useCallback(
      (tag, signal) => {
        // Revalidate after a hidden tab resumes even on a 304, but never
        // fetch a node until the freshly checked tree still contains it.
        void revision;
        return nodeId && nodes?.some((node) => node.id === nodeId)
          ? api.trafficSeries(window, nodeId, tag, signal)
          : Promise.resolve({ value: null });
      },
      [api, window, nodeId, nodes, revision],
    ),
    !!selected && hasData(selected),
    false, // Follow the tree revision instead of racing its periodic refresh.
  );
  const byParent = useMemo(() => {
    const map = new Map<string, TrafficNode[]>();
    for (const node of nodes ?? []) {
      const parent = node.parentId ?? "";
      const children = map.get(parent);
      if (children) children.push(node);
      else map.set(parent, [node]);
    }
    return map;
  }, [nodes]);

  // Four levels at most: all tunnels, a profile, a domain and a hostname.
  const items = useMemo(() => {
    function build(parent: string, depth: number): TreeListItem[] {
      return (byParent.get(parent) ?? []).map((node) => ({
        id: node.id,
        label: node.label,
        description: hasData(node)
          ? formatRate(node.requestsPerMin, "req/min") +
            " · " +
            formatRate(node.mbps, "Mbps")
          : "No recent rate",
        // Only a scope that is not current carries a badge.
        endContent:
          node.state === "ok" ? undefined : <TrafficStatus node={node} />,
        children: depth < 3 ? build(node.id, depth + 1) : undefined,
      }));
    }
    return build("", 0);
  }, [byParent]);
  // Domains start closed and every other parent open, until someone toggles.
  const parents = useMemo(
    () => (nodes ?? []).filter((node) => byParent.has(node.id)),
    [nodes, byParent],
  );
  const expandedIds = useMemo(
    () =>
      parents
        .filter((node) => visibility[node.id] ?? node.kind !== "domain")
        .map((node) => node.id),
    [parents, visibility],
  );

  return (
    <section className="stack traffic-page" aria-labelledby="traffic-heading">
      <div className="panel traffic-intro">
        <div className="bar">
          <Heading level={2} id="traffic-heading">
            Cloudflare edge traffic
          </Heading>
          <SegmentedControl
            aria-label="Traffic time window"
            className="max-w-full"
            value={window}
            onValueChange={(value) => {
              const choice = windows.find(([key]) => key === value);
              if (choice) setWindow(choice[0]);
            }}
          >
            {windows.map(([value, label]) => (
              <SegmentedControl.Item
                key={value}
                value={value}
                aria-label={label}
              >
                {value === "1h" ? "1 hour" : label.replace(/^Last /, "")}
              </SegmentedControl.Item>
            ))}
          </SegmentedControl>
        </div>
        <Text color="subtle">
          Counted at Cloudflare’s edge. Cache hits and blocked requests never
          reach Pangolin. Rates use the latest complete minute.
        </Text>
        <div className="line tight small">
          {root?.updatedAt && (
            <Text render={<span />} color="subtle" size="sm">
              Updated {ago(root.updatedAt)}
            </Text>
          )}
          {nodes?.some((node) => node.estimate) && (
            <Badge color="neutral">Estimate</Badge>
          )}
        </div>
      </div>
      {tree.failed && showError && (
        <Banner
          type="danger"
          title={
            tree.value ? "Traffic refresh failed" : "Traffic could not load"
          }
        >
          {tree.value
            ? "Showing the last available figures. Trying again."
            : "Trying again."}
        </Banner>
      )}
      {!nodes && !tree.failed && <TrafficSkeleton />}
      {nodes && (
        <div className="traffic-columns">
          <section
            className="panel traffic-scope"
            aria-labelledby="traffic-scope-title"
          >
            <Heading level={2} id="traffic-scope-title" className="panel-head">
              Tunnels and hostnames
            </Heading>
            {items.length > 0 ? (
              <TreeList
                aria-labelledby="traffic-scope-title"
                className="traffic-tree"
                items={items}
                expandedIds={expandedIds}
                onExpandedChange={(ids) =>
                  setVisibility(
                    Object.fromEntries(
                      parents.map((node) => [node.id, ids.includes(node.id)]),
                    ),
                  )
                }
                selectedId={nodeId ?? null}
                onSelectedChange={setSelection}
              />
            ) : (
              <Text color="subtle" className="traffic-placeholder">
                No managed hostnames yet.
              </Text>
            )}
          </section>
          {selected && (
            <section
              className="panel traffic-detail"
              aria-labelledby="traffic-detail-title"
            >
              <div className="bar">
                <Heading level={2} id="traffic-detail-title">
                  {selected.label}
                </Heading>
                <TrafficStatus node={selected} />
              </div>
              {selected.partial && (
                <Text color="subtle">
                  Partial totals. Some included scopes have no current data.
                </Text>
              )}
              {selected.updatedAt && selected.state === "stale" && (
                <Text color="subtle">
                  Last updated {ago(selected.updatedAt)} (
                  {when(selected.updatedAt)}).
                </Text>
              )}
              {selected.reason && selected.state !== "ok" && (
                <Text color="subtle">{formatReason(selected)}</Text>
              )}
              {selected.state === "loading" && (
                <LoadingPanel
                  label={"Loading traffic for " + selected.label + "…"}
                />
              )}
              {selected.state === "unavailable" && !selected.reason && (
                <Text color="subtle">
                  Traffic is unavailable for this scope.
                </Text>
              )}
              {selected.state === "no-traffic" && (
                <Text color="subtle">No requests in this window.</Text>
              )}
              {hasData(selected) && (
                <>
                  <div className="traffic-totals">
                    <Metric
                      label="Requests"
                      value={formatCount(selected.requests)}
                    />
                    <Metric
                      label="Response bytes"
                      value={formatBytes(selected.bytes)}
                    />
                    <Metric
                      label="HTTP 4xx"
                      value={formatCount(selected.clientErrors)}
                    />
                    <Metric
                      label="HTTP 5xx"
                      value={formatCount(selected.serverErrors)}
                    />
                  </div>
                  {series.failed && (
                    <Text color="danger" role="status">
                      Chart refresh failed.{" "}
                      {series.value
                        ? "Showing the last available intervals."
                        : "Trying again."}
                    </Text>
                  )}
                  {!series.value && !series.failed && (
                    <LoadingPanel label="Loading intervals…">
                      <ChartSkeleton />
                    </LoadingPanel>
                  )}
                  {series.value && (
                    <TrafficChart
                      buckets={series.value.buckets ?? []}
                      label={selected.label}
                    />
                  )}
                  <Text color="subtle" size="sm">
                    {selected.cacheServed == null
                      ? "Cache-hit share unavailable."
                      : formatCount(selected.cacheServed) +
                        " cache hits" +
                        (selected.requests > 0 &&
                        selected.cacheServed <= selected.requests
                          ? " (" +
                            new Intl.NumberFormat(undefined, {
                              style: "percent",
                              maximumFractionDigits: 1,
                            }).format(
                              selected.cacheServed / selected.requests,
                            ) +
                            ")."
                          : ".")}
                  </Text>
                </>
              )}
            </section>
          )}
        </div>
      )}
    </section>
  );
}
