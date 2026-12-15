import {
  ArrowUpRight,
  BookOpen,
  CircleCheck,
  CircleX,
  CircleMinus,
  FolderGit2,
  Globe,
  History,
  Info,
  MessagesSquare,
  Radio,
  Route,
} from "lucide-react";
import type { Run } from "./api";
import type { Ui } from "./App";
import { CloudflaredUpdates } from "./CloudflaredUpdates";
import { counts, triggerLabel } from "./hosts";
import { ago, Banner, Brand, plural, StatusBadge, when } from "./ui";

const repo = "https://github.com/hhftechnology/pangolin-cloudflare-tunnel";
const links = [
  ["Documentation", repo + "/blob/main/README.md", BookOpen],
  ["Source on GitHub", repo, FolderGit2],
  ["Community forum", "https://forum.hhf.technology", MessagesSquare],
] as const;

export function ProjectLinks({ sidebar = false }: { sidebar?: boolean }) {
  return (
    <div className="project-links">
      {links.map(([label, href, Icon]) => (
        <a key={label} href={href} target="_blank" rel="noopener noreferrer">
          {sidebar && <Icon size={16} />}
          {label}
          <ArrowUpRight size={14} />
        </a>
      ))}
    </div>
  );
}

export function Footer({ version }: { version: string }) {
  return (
    <footer className="panel summary">
      <h2 className="line">
        <Info size={16} />
        Project
      </h2>
      <div className="bar">
        <div className="line">
          <Brand />
          <code className="subtle">{version}</code>
        </div>
        <ProjectLinks />
      </div>
    </footer>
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

function Ring({ percent, label }: { percent: number; label: string }) {
  return (
    <div className="health-ring" role="img" aria-label={label}>
      <svg
        viewBox="0 0 100 100"
        aria-hidden="true"
        fill="none"
        strokeWidth="12"
      >
        <circle cx="50" cy="50" r="42" stroke="currentColor" />
        <circle
          className="good"
          cx="50"
          cy="50"
          r="42"
          pathLength="100"
          stroke="currentColor"
          strokeDasharray={percent + " 100"}
        />
      </svg>
      <strong>
        {Number.isFinite(percent) ? Math.round(percent) + "%" : "–"}
      </strong>
    </div>
  );
}

export function Overview({ ui }: { ui: Ui }) {
  const { state, navigate } = ui;
  const { status, settings } = state;
  const c = counts(status.hosts);
  const tunnel = status.tunnel;
  const connections = tunnel?.connections ?? [];
  const healthy = tunnel?.status === "healthy";
  const last = state.history?.[0];
  const sourceName =
    settings.routerSource === "pangolin" ? "Pangolin" : "Traefik";

  return (
    <>
      {status.lastPollError && (
        <Banner type="danger" title={sourceName + " cannot be read"}>
          {status.lastPollError}. Cloudflare is left as it is until the routers
          can be read again.
        </Banner>
      )}
      {status.tunnelError && (
        <Banner type="warning" title="Tunnel status unavailable">
          {status.tunnelError}
        </Banner>
      )}
      {settings.dryRun && (
        <Banner type="warning" title="Dry run: Cloudflare is not changed">
          Syncs only record what they would do. Set DRY_RUN=false to apply
          changes.
        </Banner>
      )}
      {!settings.persistent && (
        <Banner type="warning" title="Settings are not saved to disk">
          The data directory is not writable, so hostname settings and history
          are lost on restart. Mount a writable volume at {"/data"}.
        </Banner>
      )}
      {status.warnings.map((w) => (
        <Banner key={w} type="warning" title={w} />
      ))}

      <section aria-label="Summary">
        <dl className="totals counts">
          <div>
            <dt className="line tight">
              <Globe size={14} /> Hostnames found
            </dt>
            <dd>{c.total}</dd>
          </div>
          <div>
            <dt className="line tight">
              <CircleCheck size={14} /> Published
            </dt>
            <dd>{c.published}</dd>
          </div>
          <div>
            <dt className="line tight">
              <CircleX size={14} /> Need attention
            </dt>
            <dd>{c.attention}</dd>
          </div>
          <div>
            <dt className="line tight">
              <Route size={14} /> {sourceName} routers
            </dt>
            <dd>{status.routers}</dd>
          </div>
        </dl>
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
            <Ring
              percent={Math.min(connections.length, 4) * 25}
              label={plural(connections.length, "connection")}
            />
            <ul className="legend">
              <li>
                <Radio /> {tunnel?.name ?? settings.tunnelId}
              </li>
              <li>
                Connections <strong>{connections.length}</strong>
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
            <button
              type="button"
              className="jump"
              onClick={() => navigate("Services")}
            >
              View services
            </button>
          </div>
          <div className="line chart">
            <Ring
              percent={c.total ? (c.published * 100) / c.total : NaN}
              label={c.published + " of " + c.total + " hostnames published"}
            />
            <ul className="legend">
              <li>
                <CircleCheck className="good" /> Published{" "}
                <strong>{c.published}</strong>
              </li>
              <li>
                <CircleMinus className="warn" /> Not published{" "}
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
          <h2 id="recent" className="line">
            <History size={16} /> Recent changes
          </h2>
          <button
            type="button"
            className="jump"
            onClick={() => navigate("Activity")}
          >
            View activity
          </button>
        </div>
        {last ? (
          <ul>
            {(state.history ?? []).slice(0, 5).map((run) => (
              <li key={run.id} className="row bar">
                <div>
                  <strong>{runLabel[run.result]}</strong>
                  <p className="subtle">
                    {when(run.startedAt)} ·{" "}
                    {plural(run.operations?.length ?? 0, "change")} ·{" "}
                    {plural(run.published, "hostname")} published
                  </p>
                </div>
                <StatusBadge tone={runTone(run.result)}>
                  {triggerLabel[run.trigger] ?? run.trigger}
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
