import { useEffect, useRef, useState, type ReactNode } from "react";
import { FileDiff, History } from "lucide-react";
import {
  errorText,
  type Api,
  type DNSChange,
  type Operation,
  type Plan,
  type Run,
} from "./api";
import type { Ui } from "./App";
import { runLabel, runTone } from "./Overview";
import { triggerLabel } from "./hosts";
import { Accordion } from "../yads/components/Accordion";
import { Panel } from "../yads/components/Panel";
import {
  Banner,
  Button,
  Empty,
  Heading,
  LoadingPanel,
  plural,
  StatusBadge,
  Text,
  when,
} from "./ui";

export function useActivityPreview(api: Api, active: boolean) {
  const [open, setOpen] = useState(false);
  const [checking, setChecking] = useState(false);
  const [plan, setPlan] = useState<Plan>();
  const [error, setError] = useState("");
  const pending = useRef<AbortController | undefined>(undefined);
  const previewButton = useRef<HTMLButtonElement>(null);

  function cancelRequest() {
    pending.current?.abort();
    pending.current = undefined;
  }

  useEffect(() => {
    if (!active) {
      setOpen(false);
      setChecking(false);
    }
    return cancelRequest;
  }, [active]);

  async function preview() {
    if (pending.current) return;
    const request = new AbortController();
    pending.current = request;
    setOpen(true);
    setChecking(true);
    setError("");
    setPlan(undefined);
    try {
      const plan = await api.plan(request.signal);
      if (pending.current === request) setPlan(plan);
    } catch (e) {
      if (pending.current === request) setError(errorText(e));
    } finally {
      if (pending.current === request) {
        pending.current = undefined;
        setChecking(false);
      }
    }
  }

  return {
    trigger: (
      <Button
        ref={previewButton}
        appearance="secondary"
        startIcon={FileDiff}
        aria-expanded={open}
        onClick={() => {
          if (open) close();
          else void preview();
        }}
      >
        Preview changes
      </Button>
    ),
    panel: active && (
      <Panel
        aria-label="Pending changes"
        open={open}
        finalFocus={previewButton}
        onOpenChange={(next) => {
          if (!next) close();
        }}
      >
        <Panel.Header>Pending changes</Panel.Header>
        <Panel.Body>
          {checking && <LoadingPanel label="Checking pending changes…" />}
          {error && (
            <Banner type="danger" title="Couldn’t load pending changes">
              {error}
              <Button appearance="secondary" onClick={() => void preview()}>
                Retry preview
              </Button>
            </Banner>
          )}
          {plan && <PlanView plan={plan} />}
        </Panel.Body>
      </Panel>
    ),
  };

  function close() {
    cancelRequest();
    setOpen(false);
  }
}

export function Activity({
  ui,
  previewTrigger,
}: {
  ui: Ui;
  previewTrigger: ReactNode;
}) {
  const history = ui.state.history ?? [];
  return (
    <>
      <div className="bar heading">
        <div>
          <Heading level={2}>Sync history</Heading>
          <Text color="subtle">
            The last 50 syncs that changed something, failed or were started by
            hand.
          </Text>
        </div>
        {previewTrigger}
      </div>
      {history.length === 0 ? (
        <Empty title="No syncs yet">
          <p>
            The first sync runs when the service starts. Its result shows up
            here.
          </p>
        </Empty>
      ) : (
        <Accordion
          data-testid="sync-history"
          className="stack"
          aria-label="Sync history"
          multiple
        >
          {history.map((run) => (
            <RunCard key={run.id} run={run} />
          ))}
        </Accordion>
      )}
    </>
  );
}

const operationLabel: Record<Operation["result"], string> = {
  success: "Succeeded",
  failed: "Failed",
  skipped: "Skipped",
  planned: "Planned",
};

const operationKind: Record<Operation["kind"], string> = {
  access: "Cloudflare Access",
  dns: "DNS",
  ingress: "Ingress",
  state: "State",
};
const accessAction: Record<string, string> = {
  protect: "protect hostname",
  "bulk-protect": "protect hostname in bulk",
  unpublish: "unpublish and remove Access",
  "make-public": "make public",
};

function RunCard({ run }: { run: Run }) {
  const ops = run.operations ?? [];
  const failed = ops.filter((o) => o.result === "failed").length;
  return (
    <Accordion.Item
      className="panel"
      value={String(run.id)}
      data-testid="sync-run"
    >
      <Accordion.Trigger
        startIcon={History}
        className="run-head"
        data-testid="sync-run-trigger"
      >
        <div className="line">
          <StatusBadge tone={runTone(run.result)}>
            {runLabel[run.result]}
          </StatusBadge>
          <Text render={<span />} size="sm" color="subtle">
            {when(run.startedAt)} · {triggerLabel[run.trigger] ?? run.trigger}
          </Text>
        </div>
        <div className="line tight">
          <span className="subtle small">
            {plural(ops.length, "change")}
            {failed > 0 && ", " + failed + " failed"}
          </span>
        </div>
      </Accordion.Trigger>
      <Accordion.Panel keepMounted>
        {run.error && <p className="row problem">{run.error}</p>}
        {ops.length === 0 ? (
          <p className="row subtle">{emptyRunText(run)}</p>
        ) : (
          <ul>
            {ops.map((op, i) => (
              <li key={i} className="row op">
                <code>{op.target}</code>
                <span className="subtle">
                  {operationKind[op.kind] ?? op.kind}{" "}
                  {op.action === "read"
                    ? "could not be read"
                    : op.kind === "access"
                      ? (accessAction[op.action] ?? op.action)
                      : op.action}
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
                    {operationLabel[op.result]}
                  </StatusBadge>
                  {op.error && (
                    <span className="problem small">{op.error}</span>
                  )}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Accordion.Panel>
    </Accordion.Item>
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
  const warnings = [...new Set(plan.warnings ?? [])];
  const incomplete =
    warnings.length > 0 || unreadable.length > 0 || held.length > 0;
  return (
    <div className="stack">
      {incomplete && (
        <Banner type="warning" title="Preview has warnings">
          <ul className="pl-4 list-disc">
            {warnings.map((warning) => (
              <li key={warning}>{warning}</li>
            ))}
            {unreadable.length > 0 && (
              <li>
                Could not read DNS for {plural(unreadable.length, "zone")}.
                Those records were left alone.
              </li>
            )}
            {held.length > 0 && (
              <li>
                Kept {plural(held.length, "route")} until its router can be read
                again.
              </li>
            )}
          </ul>
        </Banner>
      )}
      {nothing ? (
        <Text>
          {incomplete
            ? "No changes are planned for the parts that could be verified."
            : "Cloudflare already matches. A sync would change nothing."}
        </Text>
      ) : (
        <>
          <Text color="subtle">
            Nothing has changed yet. These changes are made on the next sync.
          </Text>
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
            <Text color="subtle">
              Routes added outside this service stay as they are:{" "}
              {kept.map((h, i) => (
                <span key={h}>
                  {i > 0 && ", "}
                  <code>{h}</code>
                </span>
              ))}
            </Text>
          )}
          {held.length > 0 && (
            <Text color="subtle">
              Routes kept until their router can be read again:{" "}
              {held.map((h, i) => (
                <span key={h}>
                  {i > 0 && ", "}
                  <code>{h}</code>
                </span>
              ))}
            </Text>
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
