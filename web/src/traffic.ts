import { useEffect, useState } from "react";

export const windows = [
  ["1h", "Last hour"],
  ["24h", "Last 24 hours"],
  ["7d", "Last 7 days"],
] as const;
export type TrafficWindow = (typeof windows)[number][0];
export type TrafficState =
  "ok" | "no-traffic" | "stale" | "unavailable" | "loading";
export type TrafficKind = "all" | "profile" | "domain" | "host";

export type TrafficCounts = {
  requests: number;
  bytes: number;
  clientErrors: number;
  serverErrors: number;
  cacheServed?: number;
  estimate?: boolean;
};
export type TrafficNode = TrafficCounts & {
  id: string;
  parentId?: string;
  kind: TrafficKind;
  label: string;
  state: TrafficState;
  reason?: string;
  /** When a rate-limited scope will next be read from Cloudflare. */
  retryAt?: string;
  updatedAt?: string;
  requestsPerMin: number;
  mbps: number;
  partial?: boolean;
};
export type TrafficTree = { nodes: TrafficNode[] };
export type TrafficBucket = TrafficCounts & { start: string };
export type TrafficSeries = { buckets: TrafficBucket[] };
export type Conditional<T> = { etag?: string; value: T | null };

const count = new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 });
const short = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 });

export const formatCount = (value: number) => count.format(value);
export const formatRate = (value: number, unit: string) =>
  (value > 0 && value < 0.01 ? "<0.01" : short.format(value)) + " " + unit;

/** "Cloudflare analytics rate limited, retrying after 10:42" in local time. */
export function formatReason(node: Pick<TrafficNode, "reason" | "retryAt">) {
  if (!node.reason || !node.retryAt) return node.reason;
  const at = new Date(node.retryAt);
  if (Number.isNaN(at.getTime())) return node.reason;
  return (
    node.reason +
    ", retrying after " +
    at.toLocaleTimeString(undefined, { timeStyle: "short" })
  );
}

export function formatBytes(bytes: number) {
  const scales = ["B", "kB", "MB", "GB", "TB", "PB"];
  const index = Math.max(
    0,
    Math.min(scales.length - 1, Math.floor(Math.log10(bytes || 1) / 3)),
  );
  return short.format(bytes / Math.pow(1000, index)) + " " + scales[index];
}

type Result<T> = { value?: T; failed: boolean; resumed?: number };
const empty = { failed: false };
export const TRAFFIC_INTERVAL = 30_000;

export function useTrafficResource<T>(
  load: (etag?: string, signal?: AbortSignal) => Promise<Conditional<T>>,
  enabled = true,
  poll = true,
): Result<T> {
  const [result, setResult] = useState<{
    owner: typeof load;
    data: Result<T>;
  }>();
  useEffect(() => {
    if (!enabled) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let current: AbortController | undefined;
    let tag: string | undefined;
    let stopped = false;
    function stopRequest() {
      clearTimeout(timer);
      current?.abort();
      current = undefined;
    }
    function update(data: Result<T>) {
      setResult({ owner: load, data });
    }
    async function tick(resume = false) {
      stopRequest();
      if (stopped || document.hidden) return;
      const request = new AbortController();
      current = request;
      const timeout = setTimeout(() => request.abort("timeout"), 15_000);
      try {
        const reply = await load(tag, request.signal);
        if (current !== request || request.signal.aborted) return;
        tag = reply.etag;
        if (reply.value != null) update({ value: reply.value, failed: false });
        else {
          setResult((previous) =>
            previous?.owner === load
              ? {
                  owner: load,
                  data: {
                    ...previous.data,
                    failed: false,
                    resumed: (previous.data.resumed ?? 0) + Number(resume),
                  },
                }
              : previous,
          );
        }
      } catch {
        if (
          current !== request ||
          (request.signal.aborted && request.signal.reason !== "timeout")
        )
          return;
        // Keep the last good snapshot visible during dashboard connectivity loss.
        setResult((previous) => ({
          owner: load,
          data: {
            value: previous?.owner === load ? previous.data.value : undefined,
            failed: true,
          },
        }));
      } finally {
        clearTimeout(timeout);
        if (current === request) {
          current = undefined;
          if (poll && !stopped && !document.hidden)
            timer = setTimeout(() => void tick(), TRAFFIC_INTERVAL);
        }
      }
    }
    function visibilityChanged() {
      stopRequest();
      if (poll && !document.hidden) void tick(true);
    }
    document.addEventListener("visibilitychange", visibilityChanged);
    void tick();
    return () => {
      stopped = true;
      stopRequest();
      document.removeEventListener("visibilitychange", visibilityChanged);
    };
  }, [load, enabled, poll]);
  return enabled && result?.owner === load ? result.data : empty;
}
