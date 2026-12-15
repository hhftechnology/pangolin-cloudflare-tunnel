import {
  BookOpen,
  CircleCheck,
  CircleX,
  CircleMinus,
  FolderGit2,
  Globe,
  History,
  MessagesSquare,
  Radio,
  Route,
} from "lucide-react";
import type { Run } from "./api";
import type { Ui } from "./App";
import { CloudflaredUpdates } from "./CloudflaredUpdates";
import { counts, triggerLabel } from "./hosts";
import { Link } from "../yads/components/Link";
import { Metric } from "../yads/components/Metric/Metric";
import {
  ago,
  Banner,
  Heading,
  Icon,
  plural,
  StatusBadge,
  Text,
  when,
} from "./ui";

const repo = "https://github.com/hhftechnology/pangolin-cloudflare-tunnel";
const links = [
  ["Documentation", repo + "/blob/main/README.md", BookOpen],
  ["Source on GitHub", repo, FolderGit2],
  ["Community forum", "https://forum.hhf.technology", MessagesSquare],
] as const;

export function ProjectLinks() {
  return (
    <div className="project-links">
      {links.map(([label, href, glyph]) => (
        <Link key={label} href={href} external>
          <span className="line tight">
            <Icon icon={glyph} />
            {label}
          </span>
        </Link>
      ))}
    </div>
  );
}

export function runTone(result: Run["result"]) {
  return result === "success" || result === "unchanged"
    ? "good"
    : result === "partial" || result === "held" || result === "dry-run"
      ? "wait"
      : "bad";
}

export const runLabel: Record<Run["result"], string> = {
  success: "Applied",
  unchanged: "No changes",
  partial: "Partly applied",
  failed: "Failed",
  held: "Held back",
  "dry-run": "Dry run",
};

export function Overview({ ui }: { ui: Ui }) {
  const { state } = ui;
  const { status, settings } = state;
  const c = counts(status.hosts);
  const tunnel = status.tunnel;
  const connections = tunnel?.connections ?? [];
  const healthy = tunnel?.status === "healthy";
  const last = state.history?.[0];
  const sourceName =
    settings.routerSource === "pangolin" ? "Pangolin" : "Traefik";

  const warnings = [...new Set(status.warnings)];
  const held = last?.result === "held";
  const alerts: { title: string; details: string; danger?: boolean }[] = [];
  if (ui.dashboardIssue)
    alerts.push({
      title: "Couldn’t complete the dashboard request",
      details: ui.dashboardIssue,
      danger: true,
    });
  if (status.lastPollError)
    alerts.push({
      title: sourceName + " cannot be read",
      details:
        status.lastPollError +
        ". Cloudflare is left as it is until the routers can be read again.",
      danger: true,
    });
  if (held)
    alerts.push({
      title: "Sync held back",
      details:
        last.error ||
        "Automatic sync is held by the hostname removal limit (SYNC_MAX_REMOVE_PERCENT). Review Activity before applying changes.",
    });
  if (status.tunnelError)
    alerts.push({
      title: "Tunnel status unavailable",
      details: status.tunnelError,
    });
  if (settings.dryRun)
    alerts.push({
      title: "Dry run is active",
      details: "Cloudflare is not changed. Set DRY_RUN=false to apply changes.",
    });
  if (!settings.persistent)
    alerts.push({
      title: "Settings are not saved to disk",
      details:
        "The data directory is not writable. Mount a writable volume at /data to keep settings and history.",
    });
  if (ui.readOnly)
    alerts.push({
      title: "Profile is inactive",
      details:
        "Preview changes in Activity, then activate the profile in Settings.",
    });
  for (const details of warnings) {
    if (held && /SYNC_MAX_REMOVE_PERCENT/i.test(details)) {
      const heldAlert = alerts.find((a) => a.title === "Sync held back");
      if (heldAlert && last.error !== details) heldAlert.details = details;
    } else alerts.push({ title: "Review sync warnings", details });
  }
  const [first, ...others] = alerts;

  return (
    <>
      {first && (
        <Banner
          type={first.danger ? "danger" : "warning"}
          title={first.title}
          onDismiss={ui.dashboardIssue ? ui.dismissDashboardIssue : undefined}
        >
          <Text render={<div />}>{first.details}</Text>
          {others.length > 0 && (
            <ul className="changes">
              {others.map((alert) => (
                <li key={alert.title + alert.details}>{alert.details}</li>
              ))}
            </ul>
          )}
        </Banner>
      )}

      <section className="totals counts" aria-label="Summary">
        <Metric
          label={
            <span className="line tight">
              <Icon icon={Globe} size="small" /> Hostnames found
            </span>
          }
          value={c.total}
        />
        <Metric
          label={
            <span className="line tight">
              <Icon icon={CircleCheck} size="small" /> Published
            </span>
          }
          value={c.published}
        />
        <Metric
          label={
            <span className="line tight">
              <Icon icon={CircleX} size="small" /> Need attention
            </span>
          }
          value={c.attention}
        />
        <Metric
          label={
            <span className="line tight">
              <Icon icon={Route} size="small" /> {sourceName} routers
            </span>
          }
          value={status.routers}
        />
      </section>

      <section className="metrics" aria-label="Health">
        <div className="panel metric">
          <div className="bar">
            <strong>Tunnel</strong>
            {tunnel ? (
              <StatusBadge
                tone={
                  healthy
                    ? "good"
                    : tunnel.status === "degraded"
                      ? "wait"
                      : "bad"
                }
              >
                {tunnel.status[0]?.toUpperCase() + tunnel.status.slice(1)}
              </StatusBadge>
            ) : (
              <StatusBadge tone="off">Unknown</StatusBadge>
            )}
          </div>
          <div className="line chart">
            <Metric label="Connections" value={connections.length} />
            <ul className="legend">
              <li>
                <Icon icon={Radio} size="small" />{" "}
                {tunnel?.name ?? settings.tunnelId}
              </li>
              <li>
                Edge{" "}
                <strong>
                  {connections.length
                    ? [
                        ...new Set(
                          connections.map((x) => x.colo_name.toUpperCase()),
                        ),
                      ].join(", ")
                    : "none"}
                </strong>
              </li>
            </ul>
          </div>
        </div>

        <div className="panel metric">
          <div className="bar">
            <strong>Hostnames</strong>
            <Link href="#Services">View services</Link>
          </div>
          <div className="stack tight-stack chart">
            {c.total > 0 && (
              <meter
                className="published-meter"
                min={0}
                max={c.total}
                value={c.published}
                aria-label={
                  c.published + " of " + c.total + " hostnames published"
                }
              />
            )}
            <ul className="legend">
              <li>
                <Icon icon={CircleCheck} size="small" /> Published{" "}
                <strong>{c.published}</strong>
              </li>
              <li>
                <Icon icon={CircleMinus} size="small" /> Not published{" "}
                <strong>{c.unpublished}</strong>
              </li>
            </ul>
          </div>
        </div>

        <div className="panel metric">
          <div className="bar">
            <strong>Sync</strong>
            {status.paused ? (
              <StatusBadge tone="wait">Paused</StatusBadge>
            ) : status.lastPollError ? (
              <StatusBadge tone="bad">Blocked</StatusBadge>
            ) : held ? (
              <StatusBadge tone="wait">Held back</StatusBadge>
            ) : (
              <StatusBadge tone="good">Watching</StatusBadge>
            )}
          </div>
          <dl className="step-list">
            <div className="bar">
              <dt className="subtle">Last check</dt>
              <dd>{ago(status.lastPoll)}</dd>
            </div>
            <div className="bar">
              <dt className="subtle">Last sync</dt>
              <dd>{ago(status.lastSync)}</dd>
            </div>
            <div className="bar">
              <dt className="subtle">Checks every</dt>
              <dd>{settings.pollSeconds}s</dd>
            </div>
            <div className="bar">
              <dt className="subtle">Full resync</dt>
              <dd>{settings.resyncSeconds ? ago(status.nextResync) : "off"}</dd>
            </div>
          </dl>
        </div>
      </section>

      <CloudflaredUpdates
        connections={
          status.tunnelError ||
          !["healthy", "degraded"].includes(tunnel?.status ?? "")
            ? []
            : connections
        }
        latest={ui.updates?.cloudflared}
      />
      <section className="panel" aria-labelledby="recent">
        <div className="bar panel-head">
          <Heading level={2} id="recent" className="line">
            <Icon icon={History} /> Recent changes
          </Heading>
          <Link href="#Activity">View activity</Link>
        </div>
        {last ? (
          <ul>
            {(state.history ?? []).slice(0, 5).map((run) => (
              <li key={run.id} className="row bar">
                <div>
                  <Text weight="semibold">
                    {triggerLabel[run.trigger] ?? run.trigger}
                  </Text>
                  <Text color="subtle">
                    {when(run.startedAt)} ·{" "}
                    {plural(run.operations?.length ?? 0, "change")} ·{" "}
                    {plural(run.published, "hostname")} published
                  </Text>
                </div>
                <StatusBadge tone={runTone(run.result)}>
                  {runLabel[run.result]}
                </StatusBadge>
              </li>
            ))}
          </ul>
        ) : (
          <p className="row subtle">No sync has run yet.</p>
        )}
      </section>
    </>
  );
}
