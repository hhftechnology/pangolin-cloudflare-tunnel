import { useEffect, useRef, useState } from "react";
import { FileDiff, History } from "lucide-react";
import { errorText, type DNSChange, type Plan, type Run } from "./api";
import type { Ui } from "./App";
import { runLabel, runTone } from "./Overview";
import { triggerLabel } from "./hosts";
import { Banner, Button, Empty, plural, StatusBadge, when } from "./ui";

export function Activity({ ui }: { ui: Ui }) {
  const history = ui.state.history ?? [];
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState("");

  const pending = useRef<AbortController | undefined>(undefined);

  useEffect(
    () => () => {
      pending.current?.abort();
      pending.current = undefined;
    },
    [],
  );

  async function preview() {
    if (pending.current) return;
    const request = new AbortController();
    pending.current = request;
    setChecking(true);
    setError("");
    try {
      const plan = await ui.api.plan(request.signal);
      if (pending.current === request)
        ui.show("Pending changes", <PlanView plan={plan} />);
    } catch (e) {
      if (pending.current === request) setError(errorText(e));
    } finally {
      if (pending.current === request) {
        pending.current = undefined;
        setChecking(false);
      }
    }
  }

  return (
    <>
      <div className="bar heading">
        <div>
          <h2>Sync history</h2>
          <p className="subtle">
            The last 50 syncs that changed something, failed or were started by
            hand.
          </p>
        </div>
        <Button
          appearance="secondary"
          startIcon={FileDiff}
          disabled={checking}
          onClick={() => void preview()}
        >
          {checking ? "Checking…" : "Preview changes"}
        </Button>
      </div>
      {error && (
        <Banner type="danger" title={error} onDismiss={() => setError("")} />
      )}
      {history.length === 0 ? (
        <Empty title="No syncs yet">
          <p>
            The first sync runs when the service starts. Its result shows up
            here.
          </p>
        </Empty>
      ) : (
        <ul className="stack" aria-label="Sync history">
          {history.map((run) => (
            <RunCard key={run.id} run={run} />
          ))}
        </ul>
      )}
    </>
  );
}

function RunCard({ run }: { run: Run }) {
  const ops = run.operations ?? [];
  const failed = ops.filter((o) => o.result === "failed").length;
  return (
    <li className="panel">
      <details>
        <summary className="bar panel-head run-head">
          <div className="line">
            <History size={16} />
            <div>
              <strong>{runLabel[run.result]}</strong>
              <p className="subtle small">
                {when(run.startedAt)} ·{" "}
                {triggerLabel[run.trigger] ?? run.trigger}
              </p>
            </div>
          </div>
          <div className="line tight">
            <span className="subtle small">
              {plural(ops.length, "change")}
              {failed > 0 && ", " + failed + " failed"}
            </span>
            <StatusBadge tone={runTone(run.result)}>
              {runLabel[run.result]}
            </StatusBadge>
          </div>
        </summary>
        {run.error && <p className="row problem">{run.error}</p>}
        {ops.length === 0 ? (
          <p className="row subtle">{emptyRunText(run)}</p>
        ) : (
          <ul>
            {ops.map((op, i) => (
              <li key={i} className="row op">
                <code>{op.target}</code>
                <span className="subtle">
                  {op.kind === "dns" ? "DNS " : "Ingress "}
                  {op.action === "read" ? "could not be read" : op.action}
                  {op.detail && ": " + op.detail}
                </span>
                <div className="stack tight-stack">
                  <StatusBadge
                    tone={
                      op.result === "success"
                        ? "good"
                        : op.result === "failed"
                          ? "bad"
                          : "off"
                    }
                  >
                    {op.result}
                  </StatusBadge>
                  {op.error && (
                    <span className="problem small">{op.error}</span>
                  )}
                </div>
              </li>
            ))}
          </ul>
        )}
      </details>
    </li>
  );
}

const dnsVerb: Record<DNSChange["action"], string> = {
  create: "Create",
  update: "Replace",
  replace: "Replace all",
  delete: "Delete",
  conflict: "Leave alone",
};

export function PlanView({ plan }: { plan: Plan }) {
  const dns = plan.dns ?? [];
  const added = plan.ingressAdded ?? [];
  const removed = plan.ingressRemoved ?? [];
  const kept = plan.ingressKept ?? [];
  const held = plan.ingressHeld ?? [];
  const unreadable = plan.unreadableZones ?? [];
  const nothing = !plan.ingressChanged && dns.length === 0;
  return (
    <div className="stack">
      {(plan.warnings ?? []).map((w) => (
        <Banner key={w} type="warning" title={w} />
      ))}
      {unreadable.length > 0 && (
        <Banner
          type="warning"
          title={
            "DNS could not be read for " +
            plural(unreadable.length, "zone") +
            ", so its records are left as they are."
          }
        />
      )}
      {nothing ? (
        <p>
          {unreadable.length > 0
            ? "Nothing else would change."
            : "Cloudflare already matches. A sync would change nothing."}
        </p>
      ) : (
        <>
          <p className="subtle">
            Nothing has changed yet. These changes are made on the next sync.
          </p>
          {plan.ingressChanged && (
            <div className="diff stack">
              <strong>Tunnel routes</strong>
              {added.length === 0 && removed.length === 0 && (
                <p>Origin settings change for existing hostnames.</p>
              )}
              {added.map((h) => (
                <p key={"+" + h}>
                  <strong>Add</strong>
                  <code>{h}</code>
                </p>
              ))}
              {removed.map((h) => (
                <p key={"-" + h}>
                  <strong>Remove</strong>
                  <code>{h}</code>
                </p>
              ))}
            </div>
          )}
          {kept.length > 0 && (
            <p className="subtle">
              Routes added outside this service stay as they are:{" "}
              {kept.map((h, i) => (
                <span key={h}>
                  {i > 0 && ", "}
                  <code>{h}</code>
                </span>
              ))}
            </p>
          )}
          {held.length > 0 && (
            <p className="subtle">
              Routes kept until their router can be read again:{" "}
              {held.map((h, i) => (
                <span key={h}>
                  {i > 0 && ", "}
                  <code>{h}</code>
                </span>
              ))}
            </p>
          )}
          {dns.length > 0 && (
            <div className="diff stack">
              <strong>DNS records</strong>
              {dns.map((c) => (
                <p key={c.action + c.name + (c.recordId ?? "")}>
                  <strong>{dnsVerb[c.action]}</strong>
                  <code>{c.name}</code>{" "}
                  <span className="subtle">
                    {c.reason ?? (c.from ? "was " + c.from : "")}
                  </span>
                </p>
              ))}
            </div>
          )}
        </>
      )}
    </div>
  );
}

// What a run with no changes listed means depends on how it ended: only an
// "unchanged" run found Cloudflare already matching.
export function emptyRunText(run: Run) {
  switch (run.result) {
    case "unchanged":
      return (
        "Cloudflare already matched. " +
        plural(run.published, "hostname") +
        " published."
      );
    case "success":
      return "Sync finished without listing any changes.";
    case "held":
      return "Nothing was changed. Use Sync now to apply it anyway.";
    case "dry-run":
      return "Dry run: nothing would change.";
    default:
      return "The sync stopped before it could change Cloudflare. Nothing was changed.";
  }
}
