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
import { SegmentedControl } from "../yads/components/SegmentedControl";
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
  Checkbox,
  Field,
  Heading,
  Icon,
  LoadingPanel,
  Text,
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
        <Suspense fallback={<LoadingPanel label="Loading Access setup…" />}>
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
          <Heading level={2}>Hostnames</Heading>
          <Text color="subtle">
            Found in{" "}
            {ui.state.settings.routerSource === "pangolin"
              ? "Pangolin"
              : "Traefik"}{" "}
            or added here. Published hostnames route through the tunnel.
          </Text>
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
            <Button appearance="secondary" startIcon={Plus} onClick={addRule}>
              Add hostname
            </Button>
          )}
        </div>
      </div>
      <SegmentedControl
        aria-label="Filter hostnames"
        className="service-filters h-auto"
        value={filter}
        onValueChange={(value) => {
          const next = filters.find(([key]) => key === value);
          if (next) setFilter(next[0]);
        }}
      >
        {filters.map(([key, label]) => (
          <SegmentedControl.Item key={key} value={key}>
            {label}
          </SegmentedControl.Item>
        ))}
      </SegmentedControl>

      {showsPangolinMiddleware && (
        <Text color="subtle" size="sm">
          Pangolin middleware badges show router configuration. The dashboard
          cannot confirm that sign-in is required.
        </Text>
      )}

      {hosts.length === 0 && rules.length === 0 ? (
        <Empty title="No hostnames yet">
          <p>
            Hostnames appear here once Pangolin or Traefik has routers with a
            Host rule. You can also add one by hand.
          </p>
          {!ui.readOnly && (
            <Button appearance="secondary" startIcon={Plus} onClick={addRule}>
              Add hostname
            </Button>
          )}
        </Empty>
      ) : (
        <section className="panel hostname-table" aria-label="Hostnames">
          <table aria-label="Hostnames">
            <thead>
              <tr>
                <th scope="col">Hostname</th>
                <th scope="col">Origin</th>
                <th scope="col">Status</th>
                {!ui.readOnly && <th scope="col">Actions</th>}
              </tr>
            </thead>
            <tbody>
              {shown.length === 0 ? (
                <tr>
                  <td colSpan={ui.readOnly ? 3 : 4}>
                    <Text color="subtle">No hostnames match.</Text>
                  </td>
                </tr>
              ) : (
                shown.map((host) => (
                  <tr key={host.hostname} data-testid="hostname-row">
                    <td>
                      <HostDetails host={host} />
                    </td>
                    <td>
                      <span className="mobile-cell-label" aria-hidden="true">
                        Origin
                      </span>
                      <HostOrigin host={host} />
                    </td>
                    <td>
                      <span className="mobile-cell-label" aria-hidden="true">
                        Status
                      </span>
                      <HostStatus host={host} />
                    </td>
                    {!ui.readOnly && (
                      <td>
                        <HostActions
                          host={host}
                          ui={ui}
                          rule={rules.find((r) => r.id === host.ruleId)}
                        />
                      </td>
                    )}
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </section>
      )}
    </>
  );
}

function HostDetails({ host: h }: { host: Host }) {
  return (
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
            {h.protectedPartly ? "Partial middleware" : "Pangolin middleware"}
          </Badge>
        )}
        {h.accessManaged && (
          <Badge color="neutral" startIcon={Shield}>
            {h.accessVerified ? "Access verified" : "Access unverified"}
          </Badge>
        )}
      </div>
      {h.pangolinUI && (
        <Text color="subtle" size="sm" className="line tight">
          <Icon icon={LayoutDashboard} size="small" /> Pangolin dashboard
        </Text>
      )}
      {h.override && (
        <Text color="subtle" size="sm">
          Customized
        </Text>
      )}
    </div>
  );
}
function HostOrigin({ host: h }: { host: Host }) {
  return (
    <div className="stack tight-stack">
      <code>{h.service || "–"}</code>
      {h.routers && h.routers.length > 0 && (
        <Text color="subtle" size="sm">
          {h.routers.join(", ")}
        </Text>
      )}
    </div>
  );
}
function HostStatus({ host: h }: { host: Host }) {
  const [label, tone] = hostStatus(h);
  const dns = h.status === "published" && h.dns ? dnsLabel[h.dns] : undefined;
  return (
    <div className="stack tight-stack">
      <div className="line tight">
        <StatusBadge tone={tone}>{label}</StatusBadge>
        {dns && <StatusBadge tone={dns[1]}>{dns[0]}</StatusBadge>}
      </div>
      {h.reason && (
        <Text color="subtle" size="sm">
          {h.reason}
        </Text>
      )}
      {h.accessIssue && h.accessIssue !== h.reason && (
        <Text color="subtle" size="sm">
          {h.accessIssue}
        </Text>
      )}
    </div>
  );
}
function HostActions({
  host: h,
  ui,
  rule,
}: {
  host: Host;
  ui: Ui;
  rule?: Rule;
}) {
  return (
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
              ui.show("Edit " + h.hostname, <RuleEditor ui={ui} rule={rule} />)
            }
          />
          <Button
            appearance="ghost"
            aria-label={"Remove " + h.hostname}
            startIcon={Trash2}
            onClick={() =>
              ui.confirm(
                "Remove " + h.hostname + "?",
                <>
                  The next sync removes {h.hostname} from the tunnel and deletes
                  its DNS record where enabled. If Traefik also serves this
                  hostname, Traefik’s route takes over.
                </>,
                (close, cancelRef) => (
                  <RemoveRule
                    ui={ui}
                    rule={rule}
                    close={close}
                    cancelRef={cancelRef}
                  />
                ),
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
      <Text color="subtle">
        Routed to <code>{host.service}</code> with the Host header set to{" "}
        {host.hostname}.
      </Text>
      <Field label="Publishing and origin" nativeLabel={false}>
        <Checkbox.Group
          className="stack"
          defaultValue={[
            ...(!o.disabled ? ["publish"] : []),
            ...((o.noTLSVerify ?? defaultTLS) ? ["noTLSVerify"] : []),
            ...(o.http2Origin ? ["http2Origin"] : []),
          ]}
        >
          <Checkbox
            name="publish"
            label="Publish through the tunnel"
            description="Turn off to remove the hostname and its DNS record from Cloudflare."
          />
          <Checkbox
            name="noTLSVerify"
            label="Skip origin certificate check"
            description={
              "For a self-signed certificate on Traefik. The default is " +
              (defaultTLS ? "on" : "off") +
              "."
            }
          />
          <Checkbox
            name="http2Origin"
            label="Use HTTP/2 to the origin"
            description="Needed for gRPC services."
          />
        </Checkbox.Group>
      </Field>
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
      <Text color="subtle">
        Publish a service that is not behind Pangolin or Traefik. A rule here
        takes over a hostname that Traefik also serves.
      </Text>
      <TextField
        name="hostname"
        label="Hostname"
        defaultValue={rule?.hostname}
        hint={
          "For example, nas." +
          (zones[0] ?? "example.com") +
          "." +
          (zones.length ? " Must be in " + zones.join(" or ") + "." : "")
        }
        autoComplete="off"
        required
      />
      <TextField
        name="service"
        label="Service URL"
        defaultValue={rule?.service}
        hint="Use the URL as cloudflared reaches it, for example http://192.168.1.10:8080. Supports HTTP, HTTPS, TCP, SSH, and RDP."
        autoComplete="off"
        required
      />
      <Field label="Publishing and origin" nativeLabel={false}>
        <Checkbox.Group
          className="stack"
          defaultValue={[
            ...(!rule?.disabled ? ["publish"] : []),
            ...(rule?.noTLSVerify ? ["noTLSVerify"] : []),
            ...(rule?.http2Origin ? ["http2Origin"] : []),
          ]}
        >
          <Checkbox name="publish" label="Publish through the tunnel" />
          <Checkbox
            name="noTLSVerify"
            label="Skip origin certificate check"
            description="For https services with a self-signed certificate."
          />
          <Checkbox name="http2Origin" label="Use HTTP/2 to the origin" />
        </Checkbox.Group>
      </Field>
    </Form>
  );
}

function RemoveRule({
  ui,
  rule,
  close,
  cancelRef,
}: {
  ui: Ui;
  rule: Rule;
  close: () => void;
  cancelRef: React.Ref<HTMLButtonElement>;
}) {
  return (
    <Form
      submit={"Remove " + rule.hostname}
      destructive
      cancel={close}
      cancelRef={cancelRef}
      action={async () => {
        await ui.api.deleteRule(rule.id);
        close();
        await ui.refresh();
      }}
    >
      {null}
    </Form>
  );
}
