import type {
  Conditional,
  TrafficSeries,
  TrafficTree,
  TrafficWindow,
} from "./traffic";

// Types mirror the Go API in internal/server and internal/reconcile.

export type ReleaseNotice = { version: string; url: string };
export type Updates = { manager?: ReleaseNotice; cloudflared?: ReleaseNotice };

export type Session = {
  authenticated: boolean;
  authMode: "password" | "none";
  csrfToken?: string;
  version: string;
};

export type OriginOptions = {
  httpHostHeader?: string;
  disableChunkedEncoding?: boolean;
  originServerName?: string;
  caPool?: string;
  tlsTimeout?: number;
  noTLSVerify?: boolean;
  matchSNItoHost?: boolean;
  http2Origin?: boolean;
  connectTimeout?: number;
  keepAliveTimeout?: number;
  keepAliveConnections?: number;
  tcpKeepAlive?: number;
  proxyType?: "" | "socks";
  noHappyEyeballs?: boolean;
};

export type HostnameDefaults = { originOptions?: OriginOptions };

export type HostOverride = {
  originOptions?: OriginOptions;
  disabled?: boolean;
  noTLSVerify?: boolean | null;
  http2Origin?: boolean;
};

export type HostStatus =
  | "published"
  | "disabled"
  | "ignored"
  | "tls-skipped"
  | "no-zone"
  | "other-entrypoint"
  | "router-disabled"
  | "pattern-rule"
  | "invalid"
  | "shadowed"
  | "removing";

// Where a hostname's route stands in Cloudflare, as opposed to in Pangolin.
export type RouteState = "live" | "pending" | "removing" | "failed";

export type DNSState =
  "ok" | "create" | "update" | "conflict" | "unknown" | "error" | "";

export type Host = {
  hostname: string;
  source: "traefik" | "pangolin" | "manual";
  routers?: string[];
  ruleId?: string;
  path?: string;
  originOptions?: OriginOptions;
  originDefaults?: OriginOptions;
  service: string;
  zone?: string;
  zoneId?: string;
  status: HostStatus;
  reason?: string;
  noTLSVerify: boolean;
  http2Origin: boolean;
  // Detected Badger middleware wiring, not verified enforcement of sign-in.
  protected: boolean;
  protectedPartly?: boolean;
  route?: RouteState;
  pangolinUI: boolean;
  accessManaged?: boolean;
  accessVerified?: boolean;
  accessIssue?: string;
  accessPolicyId?: string;
  accessSourceBound?: boolean;
  accessAutomatic?: boolean;
  accessRetirement?: "unpublish" | "make-public";
  override?: HostOverride;
  dns?: DNSState;
};

export type Connection = {
  colo_name: string;
  opened_at: string;
  origin_ip?: string;
  client_version?: string;
  is_pending_reconnect?: boolean;
};

export type Tunnel = {
  id: string;
  name: string;
  status: string;
  config_src?: string;
  connections: Connection[] | null;
};

export type EngineStatus = {
  source: string;
  paused: boolean;
  syncing: boolean;
  lastPoll: string;
  lastPollError?: string;
  lastSync: string;
  nextResync: string;
  routers: number;
  hosts: Host[];
  warnings: string[];
  tunnel?: Tunnel;
  tunnelError?: string;
};

export type Rule = {
  id: string;
  path?: string;
  originOptions?: OriginOptions;
  hostname: string;
  service: string;
  noTLSVerify?: boolean;
  http2Origin?: boolean;
  disabled?: boolean;
  createdAt: string;
};

export type Operation = {
  kind: "ingress" | "dns" | "access" | "state";
  action: string;
  target: string;
  detail?: string;
  result: "success" | "failed" | "skipped" | "planned";
  error?: string;
};

export type Run = {
  id: string;
  trigger: string;
  startedAt: string;
  finishedAt: string;
  result: "success" | "unchanged" | "partial" | "failed" | "held" | "dry-run";
  published: number;
  error?: string;
  operations: Operation[] | null;
};

export type Zone = { id: string; domain: string };

export type TunnelProfile = {
  id: string;
  label: string;
  accountId: string;
  tunnelId: string;
  zones: Zone[];
  accessTeam?: string;
  hasToken: boolean;
  hasAccessToken: boolean;
  hasAnalyticsToken?: boolean;
  active: boolean;
  legacy?: boolean;
};

export type TunnelProfiles = { enabled: boolean; profiles: TunnelProfile[] };

export type ProfileUpdate = {
  label: string;
  token?: string;
  accessTeam?: string;
  accessToken?: string;
  analyticsToken?: string;
};

export type ProfileCreate = ProfileUpdate & {
  accountId: string;
  tunnelId: string;
  zones: Zone[];
  token: string;
};

export type Settings = {
  accountId: string;
  tunnelId: string;
  tunnelTarget: string;
  zones: Zone[];
  routerSource: string;
  routerEndpoint: string;
  entrypoints: string[];
  serviceEndpoint: string;
  skipTLSRoutes: boolean;
  originNoTLSVerify: boolean;
  pollSeconds: number;
  resyncSeconds: number;
  ignorePatterns: string[];
  dnsCleanup: boolean;
  dnsOverwrite: boolean;
  dryRun: boolean;
  maxRemovePercent: number;
  persistent: boolean;
  authMode: string;
  accessSetup?: boolean;
  version: string;
  warnings: string[];
};

export type State = {
  status: EngineStatus;
  rules: Rule[] | null;
  overrides: Record<string, HostOverride> | null;
  history: Run[] | null;
  settings: Settings;
  healthy: boolean;
};

export type DNSChange = {
  action: "create" | "update" | "replace" | "delete" | "conflict";
  zoneId: string;
  zone?: string;
  name: string;
  recordId?: string;
  type?: string;
  from?: string;
  to?: string;
  reason?: string;
};

export type Plan = {
  hosts: Host[];
  ingressChanged: boolean;
  ingressAdded: string[] | null;
  ingressRemoved: string[] | null;
  ingressKept?: string[] | null;
  ingressHeld?: string[] | null;
  unreadableZones?: string[] | null;
  dns: DNSChange[] | null;
  warnings: string[] | null;
};

export type AccessPolicy = { id: string; name: string };
export type AccessControlMode = "exclude" | "unpublished" | "public";
export type AccessControls = {
  defaultPolicyId?: string;
  hostModes: Record<string, AccessControlMode>;
};
export type AccessAction =
  "protect" | "bulk-protect" | "unpublish" | "make-public";
export type AccessChangeInput = {
  action: AccessAction;
  hostname?: string;
  hostnames?: string[];
  policyId?: string;
};
export type AccessChangeReview = {
  id?: string;
  action: AccessAction;
  entries: { hostname: string; policy?: string; issue?: string }[];
  expires?: string;
};
export type AccessChangeResult = {
  entries: { hostname: string; status: "success" | "failed"; issue?: string }[];
};

export type AccessPreview = {
  id: string;
  hostname: string;
  service: string;
  policy: string;
  expires: string;
  tunedOrigin?: boolean;
};

export type RuleInput = {
  path?: string;
  originOptions?: OriginOptions;
  hostname: string;
  service: string;
  noTLSVerify: boolean;
  http2Origin: boolean;
  disabled: boolean;
};

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
  }
}

type Method = "GET" | "POST" | "PUT" | "DELETE";

export function client(
  csrf?: string,
  onExpire?: () => void,
  profileId?: string,
) {
  async function requestRaw(
    method: Method,
    path: string,
    body?: unknown,
    signal?: AbortSignal,
    etag?: string,
  ): Promise<Response> {
    let response: Response;
    try {
      response = await fetch("/api" + path, {
        method,
        cache: "no-store",
        credentials: "same-origin",
        redirect: "error",
        headers: {
          ...(body === undefined ? {} : { "Content-Type": "application/json" }),
          ...(csrf && method !== "GET" ? { "X-CSRF-Token": csrf } : {}),
          ...(etag ? { "If-None-Match": etag } : {}),
          ...(profileId &&
          path !== "/session" &&
          path !== "/login" &&
          path !== "/logout" &&
          path !== "/updates" &&
          !path.startsWith("/traffic?") &&
          !path.startsWith("/traffic/") &&
          path !== "/profiles" &&
          !path.startsWith("/profiles/")
            ? { "X-PCT-Profile": profileId }
            : {}),
        },
        body: body === undefined ? undefined : JSON.stringify(body),
        signal,
      });
    } catch (error) {
      if (signal?.aborted) throw error;
      throw new ApiError(
        "Could not reach the service. Check that it is running.",
        0,
      );
    }
    signal?.throwIfAborted();
    if (response.status === 401 && csrf) onExpire?.();
    if (!response.ok && response.status !== 304) {
      const message = await response.json().catch(() => null);
      throw new ApiError(
        message?.error ||
          "The request failed (" + response.status + "). Try again.",
        response.status,
      );
    }
    return response;
  }
  async function request<T>(
    method: Method,
    path: string,
    body?: unknown,
    signal?: AbortSignal,
  ): Promise<T> {
    const response = await requestRaw(method, path, body, signal);
    if (response.status === 204) return undefined as T;
    return response.json() as Promise<T>;
  }
  async function conditional<T>(
    path: string,
    etag?: string,
    signal?: AbortSignal,
  ): Promise<Conditional<T>> {
    const response = await requestRaw("GET", path, undefined, signal, etag);
    return {
      etag:
        response.headers.get("ETag") ??
        (response.status === 304 ? etag : undefined),
      value: response.status === 304 ? null : ((await response.json()) as T),
    };
  }
  const host = (name: string) => "/hosts/" + encodeURIComponent(name);
  const rule = (id: string) => "/rules/" + encodeURIComponent(id);
  const profile = (id: string) => "/profiles/" + encodeURIComponent(id);
  return {
    traffic: (window: TrafficWindow, etag?: string, signal?: AbortSignal) =>
      conditional<TrafficTree>(
        "/traffic?" + new URLSearchParams({ window }),
        etag,
        signal,
      ),
    trafficSeries: (
      window: TrafficWindow,
      node: string,
      etag?: string,
      signal?: AbortSignal,
    ) =>
      conditional<TrafficSeries>(
        "/traffic/series?" + new URLSearchParams({ window, node }),
        etag,
        signal,
      ),
    profiles: (signal?: AbortSignal) =>
      request<TunnelProfiles>("GET", "/profiles", undefined, signal),
    createProfile: (input: ProfileCreate) =>
      request<TunnelProfile>("POST", "/profiles", input),
    updateProfile: (id: string, input: ProfileUpdate) =>
      request<unknown>("PUT", profile(id), input),
    setProfileActive: (id: string, active: boolean) =>
      request<unknown>(
        "POST",
        profile(id) + (active ? "/activate" : "/deactivate"),
      ),
    session: () => request<Session>("GET", "/session"),
    login: (password: string) =>
      request<Session>("POST", "/login", { password }),
    logout: () => request<void>("POST", "/logout"),
    state: (signal?: AbortSignal) =>
      request<State>("GET", "/state", undefined, signal),
    updates: (signal?: AbortSignal) =>
      request<Updates>("GET", "/updates", undefined, signal),
    plan: (signal?: AbortSignal) =>
      request<Plan>("GET", "/plan", undefined, signal),
    sync: () => request<Run>("POST", "/sync", {}),
    accessPolicies: (signal?: AbortSignal) =>
      request<AccessPolicy[]>("GET", "/access/policies", undefined, signal),
    accessControls: (signal?: AbortSignal) =>
      request<AccessControls>("GET", "/access/controls", undefined, signal),
    setAccessDefault: (policyId: string) =>
      request<AccessControls>("PUT", "/access/default", { policyId }),
    setAccessExclusion: (hostname: string, excluded: boolean) =>
      request<AccessControls>("PUT", "/access/exclusion", {
        hostname,
        excluded,
      }),
    previewAccessChange: (input: AccessChangeInput, signal?: AbortSignal) =>
      request<AccessChangeReview>(
        "POST",
        "/access/change-preview",
        input,
        signal,
      ),
    applyAccessChange: (reviewId: string, confirmHostname?: string) =>
      request<AccessChangeResult>("POST", "/access/change-apply", {
        reviewId,
        confirm: true,
        confirmHostname,
      }),
    previewAccess: (
      hostname: string,
      service: string,
      policyId: string,
      signal?: AbortSignal,
      originOptions?: OriginOptions,
    ) =>
      request<AccessPreview>(
        "POST",
        "/access/preview",
        {
          hostname,
          service,
          policyId,
          ...(originOptions && { originOptions }),
        },
        signal,
      ),
    applyAccess: (reviewId: string) =>
      request<{ hostname: string; status: string }>("POST", "/access/apply", {
        reviewId,
        confirm: true,
      }),
    hostnameDefaults: (signal?: AbortSignal) =>
      request<HostnameDefaults>("GET", "/hostname-defaults", undefined, signal),
    setHostnameDefaults: (originOptions?: OriginOptions) =>
      request<HostnameDefaults>("PUT", "/hostname-defaults", { originOptions }),
    pause: (paused: boolean) =>
      request<{ paused: boolean }>("PUT", "/pause", { paused }),
    setHost: (name: string, o: HostOverride) =>
      request<HostOverride>("PUT", host(name), o),
    resetHost: (name: string) => request<void>("DELETE", host(name)),
    createRule: (r: RuleInput) => request<Rule>("POST", "/rules", r),
    updateRule: (id: string, r: RuleInput) => request<Rule>("PUT", rule(id), r),
    deleteRule: (id: string) => request<void>("DELETE", rule(id)),
  };
}

export type Api = ReturnType<typeof client>;

export const errorText = (error: unknown) =>
  error instanceof Error ? error.message : "Could not reach the service.";

/**
 * Calls load now and then again `every` ms after each call settles, so a
 * slow answer is never overlapped by the next request. Returns a function
 * that stops it.
 */
export function startPolling(
  load: () => Promise<void>,
  every: number,
  visible = () => !document.hidden,
) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let stopped = false;
  const tick = async () => {
    try {
      if (visible()) await load();
    } catch {
      // load shows its own errors; polling carries on regardless.
    }
    if (!stopped) timer = setTimeout(tick, every);
  };
  void tick();
  return () => {
    stopped = true;
    clearTimeout(timer);
  };
}
