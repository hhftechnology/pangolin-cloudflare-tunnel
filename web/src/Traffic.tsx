import { useCallback, useMemo, useState } from "react";
import { Activity, ChevronDown, ChevronRight } from "lucide-react";
import type { Api } from "./api";
import { focusRing } from "../yads/lib/focus";
import {
  type TrafficNode,
  type TrafficWindow,
  formatBytes,
  formatCount,
  formatRate,
  useTrafficResource,
  windows,
} from "./traffic";
import { TrafficChart } from "./trafficChart";
import { ago, Banner, Button, StatusBadge, when } from "./ui";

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

export function Traffic({ api }: { api: Api }) {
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

  function list(parent: string, depth = 0) {
    const rows = byParent.get(parent);
    if (!rows?.length || depth > 3) return null;
    return (
      <ul className="traffic-level">
        {rows.map((node) => {
          const expandable = byParent.has(node.id);
          const expanded =
            expandable && (visibility[node.id] ?? node.kind !== "domain");
          return (
            <li key={node.id}>
              <div
                className="traffic-row"
                data-selected={nodeId === node.id || undefined}
              >
                {expandable ? (
                  <Button
                    appearance="ghost"
                    className="traffic-expand"
                    aria-label={
                      (expanded ? "Collapse " : "Expand ") + node.label
                    }
                    aria-expanded={expanded}
                    startIcon={expanded ? ChevronDown : ChevronRight}
                    onClick={() =>
                      setVisibility((current) => ({
                        ...current,
                        [node.id]: !expanded,
                      }))
                    }
                  />
                ) : (
                  <span className="traffic-expand" />
                )}
                <button
                  className={["traffic-choice", ...focusRing].join(" ")}
                  type="button"
                  aria-pressed={nodeId === node.id}
                  onClick={() => setSelection(node.id)}
                >
                  <span className="traffic-label">{node.label}</span>
                  <span className="traffic-rates small subtle">
                    {hasData(node)
                      ? formatRate(node.requestsPerMin, "req/min") +
                        " · " +
                        formatRate(node.mbps, "Mbps")
                      : "No recent rate"}
                  </span>
                </button>
                <TrafficStatus node={node} />
              </div>
              {expanded && list(node.id, depth + 1)}
            </li>
          );
        })}
      </ul>
    );
  }

  return (
    <section className="stack traffic-page" aria-labelledby="traffic-heading">
      <div className="panel traffic-intro">
        <div className="bar">
          <h2 id="traffic-heading" className="line">
            <Activity size={18} /> Cloudflare edge traffic
          </h2>
          <div
            className="line tight"
            role="group"
            aria-label="Traffic time window"
          >
            {windows.map(([value, label]) => (
              <Button
                key={value}
                appearance={window === value ? "primary" : "secondary"}
                aria-pressed={window === value}
                onClick={() => setWindow(value)}
              >
                {label}
              </Button>
            ))}
          </div>
        </div>
        <p className="subtle">
          Counted at Cloudflare’s edge. Cache hits and blocked requests never
          reach Pangolin. Rates use the latest complete minute.
        </p>
        <div className="line tight small">
          {root?.updatedAt && (
            <span className="subtle">Updated {ago(root.updatedAt)}</span>
          )}
          {nodes?.some((node) => node.estimate) && (
            <StatusBadge tone="wait">Estimate</StatusBadge>
          )}
        </div>
      </div>
      {tree.failed && (
        <Banner
          type="danger"
          title={
            tree.value
              ? "Traffic refresh failed. Showing the last available figures."
              : "Traffic could not be loaded. Trying again."
          }
        />
      )}
      {!nodes && !tree.failed && (
        <div className="panel traffic-loading" role="status">
          <span>Loading traffic…</span>
          <span aria-hidden="true" />
          <span aria-hidden="true" />
          <span aria-hidden="true" />
        </div>
      )}
      {nodes && (
        <div className="traffic-columns">
          <section
            className="panel traffic-scope"
            aria-labelledby="traffic-scope-title"
          >
            <h2 id="traffic-scope-title" className="panel-head">
              Tunnels and hostnames
            </h2>
            {list("") ?? (
              <p className="traffic-placeholder subtle">
                No managed hostnames yet.
              </p>
            )}
          </section>
          {selected && (
            <section
              className="panel traffic-detail"
              aria-labelledby="traffic-detail-title"
            >
              <div className="bar">
                <h2 id="traffic-detail-title">{selected.label}</h2>
                <TrafficStatus node={selected} />
              </div>
              {selected.partial && (
                <p className="subtle">
                  Partial totals. Some included scopes have no current data.
                </p>
              )}
              {selected.updatedAt && selected.state === "stale" && (
                <p className="subtle">
                  Last updated {ago(selected.updatedAt)} (
                  {when(selected.updatedAt)}).
                </p>
              )}
              {selected.reason && selected.state !== "ok" && (
                <p className="subtle">{selected.reason}</p>
              )}
              {selected.state === "loading" && (
                <p role="status" className="subtle">
                  Loading traffic for {selected.label}…
                </p>
              )}
              {selected.state === "unavailable" && !selected.reason && (
                <p className="subtle">Traffic is unavailable for this scope.</p>
              )}
              {selected.state === "no-traffic" && (
                <p className="subtle">No requests in this window.</p>
              )}
              {hasData(selected) && (
                <>
                  <dl className="traffic-totals">
                    <TrafficTotal
                      label="Requests"
                      value={formatCount(selected.requests)}
                    />
                    <TrafficTotal
                      label="Response bytes"
                      value={formatBytes(selected.bytes)}
                    />
                    <TrafficTotal
                      label="HTTP 4xx"
                      value={formatCount(selected.clientErrors)}
                    />
                    <TrafficTotal
                      label="HTTP 5xx"
                      value={formatCount(selected.serverErrors)}
                    />
                  </dl>
                  {series.failed && (
                    <p className="problem" role="status">
                      Chart refresh failed.{" "}
                      {series.value
                        ? "Showing the last available intervals."
                        : "Trying again."}
                    </p>
                  )}
                  {!series.value && !series.failed && (
                    <p className="subtle" role="status">
                      Loading intervals…
                    </p>
                  )}
                  {series.value && (
                    <TrafficChart
                      buckets={series.value.buckets ?? []}
                      label={selected.label}
                    />
                  )}
                  <p className="subtle small">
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
                  </p>
                </>
              )}
            </section>
          )}
        </div>
      )}
    </section>
  );
}

function TrafficTotal({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <dt className="subtle small">{label}</dt>
      <dd>{value}</dd>
    </div>
  );
}
