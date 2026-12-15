import { Component, lazy, Suspense, useState, type ReactNode } from "react";
import {
  LayoutDashboard,
  Pencil,
  Plus,
  RotateCcw,
  Route,
  Search,
  Shield,
  Trash2,
} from "lucide-react";
import type { Host, Rule, RuleInput } from "./api";
import type { Ui } from "./App";

import {
  dnsLabel,
  filterHosts,
  hostStatus,
  sourceLabel,
  type Filter,
} from "./hosts";
import { InputGroup } from "../yads/components/Input";
import {
  Badge,
  Banner,
  Button,
  checked,
  Empty,
  field,
  Form,
  StatusBadge,
  Switch,
  TextField,
} from "./ui";

const AccessEditor = lazy(() =>
  import("./AccessEditor").then((module) => ({ default: module.AccessEditor })),
);

class AccessDialogBoundary extends Component<
  { children: ReactNode; close: () => void },
  { failed: boolean }
> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <div className="stack">
        <Banner type="danger" title="Access setup could not be loaded" />
        <p>
          Reload to try again, or close this dialog to keep using the dashboard.
        </p>
        <div className="line">
          <Button appearance="secondary" onClick={this.props.close}>
            Close setup
          </Button>
          <Button onClick={() => window.location.reload()}>Reload page</Button>
        </div>
      </div>
    );
  }
}

function openAccessEditor(ui: Ui, pending?: Host) {
  ui.showScoped(
    pending ? "Resume protected hostname" : "Protect a new hostname",
    (close) => (
      <AccessDialogBoundary close={close}>
        <Suspense fallback={<p role="status">Loading Access setup…</p>}>
          <AccessEditor ui={{ ...ui, close }} pending={pending} />
        </Suspense>
      </AccessDialogBoundary>
    ),
  );
}

const filters: [Filter, string][] = [
  ["all", "All"],
  ["published", "Published"],
  ["off", "Not published"],
  ["attention", "Needs attention"],
];

export function Services({ ui }: { ui: Ui }) {
  const [search, setSearch] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const hosts = ui.state.status.hosts;
  const shown = filterHosts(hosts, filter, search);
  const showsPangolinMiddleware = shown.some(
    (h) => h.protected || h.protectedPartly,
  );
  const rules = ui.state.rules ?? [];

  function addRule() {
    ui.show("Add a hostname", <RuleEditor ui={ui} />);
  }

  return (
    <>
      <div className="bar heading">
        <div>
          <h2>Hostnames</h2>
          <p className="subtle">
            Found in{" "}
            {ui.state.settings.routerSource === "pangolin"
              ? "Pangolin"
              : "Traefik"}{" "}
            or added here. Published hostnames route through the tunnel.
          </p>
        </div>
        <div className="line service-actions">
          <div className="search-box">
            <InputGroup>
              <InputGroup.Addon icon={Search} />
              <InputGroup.Input
                type="search"
                aria-label="Search hostnames"
                placeholder="Search"
                value={search}
                onChange={(e) => setSearch(e.target.value)}
              />
            </InputGroup>
          </div>
          {!ui.readOnly && ui.state.settings.accessSetup && (
            <Button
              startIcon={Shield}
              appearance="secondary"
              onClick={() => openAccessEditor(ui)}
            >
              Add protected hostname
            </Button>
          )}
          {!ui.readOnly && (
            <Button startIcon={Plus} onClick={addRule}>
              Add hostname
            </Button>
          )}
        </div>
      </div>
      <div className="line tight" role="group" aria-label="Filter hostnames">
        {filters.map(([key, label]) => (
          <Button
            key={key}
            size="small"
            appearance={filter === key ? "secondary" : "ghost"}
            aria-pressed={filter === key}
            onClick={() => setFilter(key)}
          >
            {label}
          </Button>
        ))}
      </div>

      {showsPangolinMiddleware && (
        <p className="subtle small">
          Pangolin middleware badges show router configuration. The dashboard
          cannot confirm that sign-in is required.
        </p>
      )}

      {hosts.length === 0 && rules.length === 0 ? (
        <Empty title="No hostnames yet">
          <p>
            Hostnames appear here once Pangolin or Traefik has routers with a
            Host rule. You can also add one by hand.
          </p>
          {!ui.readOnly && (
            <Button startIcon={Plus} onClick={addRule}>
              Add hostname
            </Button>
          )}
        </Empty>
      ) : (
        <section className="panel" aria-label="Hostnames">
          <div className="host-row host-head subtle" aria-hidden="true">
            <span>Hostname</span>
            <span>Origin</span>
            <span>Status</span>
            <span />
          </div>
          {shown.length === 0 ? (
            <p className="row subtle">No hostnames match.</p>
          ) : (
            <ul>
              {shown.map((h) => (
                <HostRow
                  key={h.hostname}
                  host={h}
                  ui={ui}
                  rule={rules.find((r) => r.id === h.ruleId)}
                />
              ))}
            </ul>
          )}
        </section>
      )}
    </>
  );
}

function HostRow({ host: h, ui, rule }: { host: Host; ui: Ui; rule?: Rule }) {
  const [label, tone] = hostStatus(h);
  const dns = h.status === "published" && h.dns ? dnsLabel[h.dns] : undefined;
  return (
    <li className="row host-row">
      <div className="stack tight-stack">
        <strong className="hostname" data-testid="hostname">
          {h.hostname}
        </strong>
        <div className="line tight">
          <Badge color={h.source === "manual" ? "violet" : "blue"}>
            {sourceLabel[h.source]}
          </Badge>
          {(h.protected || h.protectedPartly) && (
            <Badge color="neutral" startIcon={Route}>
              {h.protectedPartly
                ? "Pangolin middleware on some paths"
                : "Pangolin middleware"}
            </Badge>
          )}
          {h.pangolinUI && (
            <Badge color="neutral" startIcon={LayoutDashboard}>
              Pangolin dashboard
            </Badge>
          )}
          {h.accessManaged && (
            <Badge color="neutral" startIcon={Shield}>
              {h.accessVerified
                ? "Cloudflare Access verified"
                : "Cloudflare Access unverified"}
            </Badge>
          )}
          {h.override && <Badge color="amber">Customized</Badge>}
        </div>
      </div>
      <div className="stack tight-stack">
        <code>{h.service || "–"}</code>
        {h.routers && h.routers.length > 0 && (
          <span className="subtle small">{h.routers.join(", ")}</span>
        )}
      </div>
      <div className="stack tight-stack">
        <div className="line tight">
          <StatusBadge tone={tone}>{label}</StatusBadge>
          {dns && <StatusBadge tone={dns[1]}>{dns[0]}</StatusBadge>}
        </div>
        {h.reason && <span className="subtle small">{h.reason}</span>}
        {h.accessIssue && h.accessIssue !== h.reason && (
          <span className="subtle small">{h.accessIssue}</span>
        )}
      </div>
      {!ui.readOnly && (
        <div className="line tight row-actions">
          {h.accessManaged &&
            !h.accessVerified &&
            ui.state.settings.accessSetup && (
              <Button
                appearance="secondary"
                onClick={() => openAccessEditor(ui, h)}
              >
                Resume
              </Button>
            )}
          {rule ? (
            <>
              <Button
                appearance="ghost"
                aria-label={"Edit " + h.hostname}
                startIcon={Pencil}
                onClick={() =>
                  ui.show(
                    "Edit " + h.hostname,
                    <RuleEditor ui={ui} rule={rule} />,
                  )
                }
              />
              <Button
                appearance="ghost"
                aria-label={"Remove " + h.hostname}
                startIcon={Trash2}
                onClick={() =>
                  ui.show(
                    "Remove " + h.hostname + "?",
                    <RemoveRule ui={ui} rule={rule} />,
                  )
                }
              />
            </>
          ) : (
            h.source !== "manual" && (
              <Button
                appearance="ghost"
                aria-label={"Edit " + h.hostname}
                startIcon={Pencil}
                onClick={() =>
                  ui.show("Edit " + h.hostname, <HostEditor ui={ui} host={h} />)
                }
              />
            )
          )}
        </div>
      )}
    </li>
  );
}

export function HostEditor({ ui, host }: { ui: Ui; host: Host }) {
  const o = host.override ?? {};
  const defaultTLS = ui.state.settings.originNoTLSVerify;
  return (
    <Form
      submit="Save"
      cancel={ui.close}
      extra={(run, busy) =>
        host.override && (
          <Button
            appearance="ghost"
            startIcon={RotateCcw}
            disabled={busy}
            onClick={() =>
              run(async () => {
                await ui.api.resetHost(host.hostname);
                ui.close();
                await ui.refresh();
              })
            }
          >
            Use defaults
          </Button>
        )
      }
      action={async (data) => {
        const noTLS = checked(data, "noTLSVerify");
        await ui.api.setHost(host.hostname, {
          disabled: !checked(data, "publish"),
          noTLSVerify: noTLS === defaultTLS ? null : noTLS,
          http2Origin: checked(data, "http2Origin"),
        });
        ui.close();
        await ui.refresh();
      }}
    >
      <p className="subtle">
        Routed to <code>{host.service}</code> with the Host header set to{" "}
        {host.hostname}.
      </p>
      <Switch
        name="publish"
        label="Publish through the tunnel"
        description="Turn off to remove the hostname and its DNS record from Cloudflare."
        defaultChecked={!o.disabled}
      />
      <Switch
        name="noTLSVerify"
        label="Skip origin certificate check"
        description={
          "For a self-signed certificate on Traefik. The default is " +
          (defaultTLS ? "on" : "off") +
          "."
        }
        defaultChecked={o.noTLSVerify ?? defaultTLS}
      />
      <Switch
        name="http2Origin"
        label="Use HTTP/2 to the origin"
        description="Needed for gRPC services."
        defaultChecked={!!o.http2Origin}
      />
    </Form>
  );
}

export function RuleEditor({ ui, rule }: { ui: Ui; rule?: Rule }) {
  const zones = ui.state.settings.zones.map((z) => z.domain).filter(Boolean);
  return (
    <Form
      submit={rule ? "Save" : "Add hostname"}
      cancel={ui.close}
      action={async (data) => {
        const input: RuleInput = {
          hostname: field(data, "hostname"),
          service: field(data, "service"),
          noTLSVerify: checked(data, "noTLSVerify"),
          http2Origin: checked(data, "http2Origin"),
          disabled: !checked(data, "publish"),
        };
        if (rule) await ui.api.updateRule(rule.id, input);
        else await ui.api.createRule(input);
        ui.close();
        await ui.refresh();
      }}
    >
      <p className="subtle">
        Publish a service that is not behind Pangolin or Traefik. A rule here
        takes over a hostname that Traefik also serves.
      </p>
      <TextField
        name="hostname"
        label="Hostname"
        placeholder={"nas." + (zones[0] ?? "example.com")}
        defaultValue={rule?.hostname}
        hint={
          zones.length ? "Must be in " + zones.join(" or ") + "." : undefined
        }
        autoComplete="off"
        required
      />
      <TextField
        name="service"
        label="Service URL"
        placeholder="http://192.168.1.10:8080"
        defaultValue={rule?.service}
        hint="http, https, tcp, ssh or rdp, as cloudflared reaches it."
        autoComplete="off"
        required
      />
      <Switch
        name="publish"
        label="Publish through the tunnel"
        defaultChecked={!rule?.disabled}
      />
      <Switch
        name="noTLSVerify"
        label="Skip origin certificate check"
        description="For https services with a self-signed certificate."
        defaultChecked={!!rule?.noTLSVerify}
      />
      <Switch
        name="http2Origin"
        label="Use HTTP/2 to the origin"
        defaultChecked={!!rule?.http2Origin}
      />
    </Form>
  );
}

function RemoveRule({ ui, rule }: { ui: Ui; rule: Rule }) {
  return (
    <Form
      submit="Remove"
      destructive
      cancel={ui.close}
      action={async () => {
        await ui.api.deleteRule(rule.id);
        ui.close();
        await ui.refresh();
      }}
    >
      <p>
        The next sync removes {rule.hostname} from the tunnel and deletes its
        DNS record. If Traefik also serves this hostname, Traefik's route takes
        over.
      </p>
    </Form>
  );
}
