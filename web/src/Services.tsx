import { useEffect, useState } from "react";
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
import {
  errorText,
  type Host,
  type HostnameDefaults,
  type Rule,
  type RuleInput,
} from "./api";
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
import { Link } from "../yads/components/Link";
import { Select } from "../yads/components/Select";
import {
  compactOptions,
  OriginHelp,
  OriginSections,
  type OriginDraft,
} from "./OriginOptions";
import {
  Badge,
  Banner,
  Button,
  Checkbox,
  Empty,
  field,
  Form,
  StatusBadge,
  Table,
  TableFrame,
  ControlFirstField,
  Heading,
  LoadingPanel,
  Icon,
  Text,
  ControlFirstTextField,
} from "./ui";

import { openAccessControls, openAccessEditor } from "./AccessDialogs";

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
          {!ui.readOnly &&
            ui.state.settings.accessSetup &&
            hosts.some((h) => h.route === "live" && !h.accessManaged) && (
              <Button
                appearance="secondary"
                onClick={() => openAccessControls(ui, { kind: "bulk" })}
              >
                Review bulk Access setup
              </Button>
            )}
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
        <TableFrame label="Hostnames" tableClassName="min-w-[46rem]">
          <colgroup>
            <col />
            <col />
            <col />
            {!ui.readOnly && <col className="w-40" />}
          </colgroup>
          <Table.Header>
            <Table.Row>
              <Table.Head>Hostname</Table.Head>
              <Table.Head>Origin</Table.Head>
              <Table.Head>Status</Table.Head>
              {!ui.readOnly && <Table.Head align="right">Actions</Table.Head>}
            </Table.Row>
          </Table.Header>
          <Table.Body>
            {shown.length === 0 ? (
              <Table.Row>
                <Table.Cell colSpan={ui.readOnly ? 3 : 4}>
                  <Text color="subtle">No hostnames match.</Text>
                </Table.Cell>
              </Table.Row>
            ) : (
              shown.map((host) => (
                <Table.Row
                  key={host.hostname}
                  hoverable
                  data-testid="hostname-row"
                >
                  <Table.Cell layout="fill">
                    <HostDetails host={host} />
                  </Table.Cell>
                  <Table.Cell layout="fill">
                    <HostOrigin host={host} />
                  </Table.Cell>
                  <Table.Cell layout="fill">
                    <HostStatus host={host} />
                  </Table.Cell>
                  {!ui.readOnly && (
                    <Table.Cell align="right">
                      <HostActions
                        host={host}
                        ui={ui}
                        rule={rules.find((r) => r.id === host.ruleId)}
                      />
                    </Table.Cell>
                  )}
                </Table.Row>
              ))
            )}
          </Table.Body>
        </TableFrame>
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
      {h.path && (
        <Text color="subtle" size="sm">
          Path: <code>{h.path}</code>
        </Text>
      )}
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
      {ui.state.settings.accessSetup && !h.hostname.includes("*") && (
        <Button
          appearance="ghost"
          aria-label={"Cloudflare Access for " + h.hostname}
          startIcon={Shield}
          onClick={() => openAccessControls(ui, { kind: "host", host: h })}
        />
      )}
      {h.accessManaged &&
        !h.accessVerified &&
        !h.accessSourceBound &&
        !h.accessAutomatic &&
        !h.accessRetirement &&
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
                <RuleEditor ui={ui} rule={rule} host={h} />,
              )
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

const originHint =
  "Use the URL as the connector reaches it, for example http://app:8080. Supports HTTP, HTTPS, TCP, SSH, RDP and SMB.";

function AccessInfo({ host, enabled }: { host?: Host; enabled?: boolean }) {
  return (
    <>
      <Text color="subtle">
        {host?.accessManaged
          ? "This hostname already uses a reviewed Cloudflare Access application. Origin settings won’t remove its protection."
          : enabled
            ? "Changing origin settings here does not attach or remove an Access application."
            : "Cloudflare Access setup is not enabled for this tunnel profile."}
      </Text>
      <Link
        href="https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/"
        external
      >
        Configure a Cloudflare Access policy
      </Link>
    </>
  );
}

export function HostEditor({ ui, host }: { ui: Ui; host: Host }) {
  const o = host.override ?? {};
  const [values, setValues] = useState<OriginDraft>(o.originOptions ?? {});
  const [publish, setPublish] = useState(!o.disabled);
  const defaults = {
    ...host.originDefaults,
    noTLSVerify: host.noTLSVerify,
    http2Origin: host.http2Origin,
  };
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
      action={async () => {
        const options = compactOptions(values);
        await ui.api.setHost(host.hostname, {
          disabled: !publish,
          noTLSVerify: o.noTLSVerify ?? null,
          http2Origin: o.http2Origin ?? false,
          ...(options && { originOptions: options }),
        });
        ui.close();
        await ui.refresh();
      }}
    >
      <Heading level={3}>Hostname</Heading>
      <div className="panel summary stack">
        <Text color="subtle" size="sm">
          Full hostname
        </Text>
        <code>{host.hostname}</code>
      </div>
      <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
        <ControlFirstTextField
          label="Path (optional)"
          value={host.path ?? ""}
          readOnly
          hint="Managed by the router source."
        />
        <ControlFirstTextField
          label="Service URL"
          value={host.service}
          readOnly
          hint="The origin comes from the selected tunnel profile."
        />
      </div>
      <Checkbox
        label="Publish through the tunnel"
        description="Turning this off removes the hostname from the tunnel at the next sync."
        checked={publish}
        onCheckedChange={setPublish}
      />
      <Heading level={3}>Additional application settings</Heading>
      <OriginHelp />
      <OriginSections
        values={values}
        defaults={defaults}
        change={(key, value) =>
          setValues((current) => ({ ...current, [key]: value }))
        }
        access={
          <AccessInfo host={host} enabled={ui.state.settings.accessSetup} />
        }
      />
    </Form>
  );
}

export function RuleEditor({
  ui,
  rule,
  host,
}: {
  ui: Ui;
  rule?: Rule;
  host?: Host;
}) {
  const zones = ui.state.settings.zones;
  const domains = [...new Set(zones.map((z) => z.domain).filter(Boolean))];
  const known = [...domains]
    .sort((a, b) => b.length - a.length)
    .find(
      (domain) =>
        rule?.hostname === domain || rule?.hostname.endsWith("." + domain),
    );
  const [domain, setDomain] = useState(known ?? domains[0] ?? "");
  const [subdomain, setSubdomain] = useState(
    rule && known && rule.hostname !== known
      ? rule.hostname.slice(0, -known.length - 1)
      : "",
  );
  const [fullHost, setFullHost] = useState(rule?.hostname ?? "");
  const [filter, setFilter] = useState("");
  const legacyZone = zones.some((zone) => !zone.domain);
  const [useFullHost, setUseFullHost] = useState(
    legacyZone && (!domains.length || Boolean(rule && !known)),
  );
  const [protect, setProtect] = useState(false);
  const [resetOrigin, setResetOrigin] = useState(false);
  const [profileDefaults, setProfileDefaults] = useState<HostnameDefaults>();
  const [defaultsError, setDefaultsError] = useState("");
  const [retryDefaults, setRetryDefaults] = useState(0);
  useEffect(() => {
    if (rule) return;
    const controller = new AbortController();
    void ui.api
      .hostnameDefaults(controller.signal)
      .then((data) => {
        if (!controller.signal.aborted) setProfileDefaults(data);
      })
      .catch((error) => {
        if (!controller.signal.aborted) setDefaultsError(errorText(error));
      });
    return () => controller.abort();
  }, [rule, ui.api, retryDefaults]);
  const [publish, setPublish] = useState(!rule?.disabled);
  const [values, setValues] = useState<OriginDraft>(rule?.originOptions ?? {});
  const entered = subdomain.trim().toLowerCase();
  const hostname = useFullHost
    ? fullHost.trim().toLowerCase()
    : domain && (entered ? entered + "." + domain : domain);
  const canProtect = !rule && ui.state.settings.accessSetup;
  const existingDefaults = {
    ...host?.originDefaults,
    noTLSVerify: resetOrigin
      ? (host?.originDefaults?.noTLSVerify ?? false)
      : (host?.noTLSVerify ?? rule?.noTLSVerify ?? false),
    http2Origin: resetOrigin
      ? (host?.originDefaults?.http2Origin ?? false)
      : (host?.http2Origin ?? rule?.http2Origin ?? false),
  };
  const defaults = rule ? existingDefaults : profileDefaults?.originOptions;
  const filtered = domains.filter(
    (item) => item === domain || item.includes(filter.trim().toLowerCase()),
  );
  return (
    <Form
      submit={
        protect ? "Continue to Access review" : rule ? "Save" : "Add hostname"
      }
      cancel={ui.close}
      action={async (data) => {
        const service = field(data, "service");
        const path = field(data, "path");
        const options = compactOptions(values);
        if (!rule && !profileDefaults)
          throw new Error(
            "Load the profile’s hostname defaults before saving.",
          );
        if (!hostname)
          throw new Error("Select a configured Cloudflare domain.");
        if (
          !useFullHost &&
          entered &&
          !/^(?:\*\.|)(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$/.test(
            entered,
          ) &&
          entered !== "*"
        ) {
          throw new Error(
            "Enter a subdomain without spaces, schemes, or paths.",
          );
        }
        if (protect) {
          if (
            !canProtect ||
            path ||
            !publish ||
            hostname.includes("*") ||
            !/^https?:\/\//i.test(service)
          ) {
            throw new Error(
              "Access review requires a new exact HTTP(S) hostname, publishing enabled, and no Path filter. Nothing was published.",
            );
          }
          openAccessEditor(ui, undefined, {
            hostname,
            service,
            originOptions: options,
          });
          return;
        }
        const input: RuleInput = {
          hostname,
          service,
          ...(path && { path }),
          ...(options && { originOptions: options }),
          noTLSVerify: resetOrigin ? false : (rule?.noTLSVerify ?? false),
          http2Origin: resetOrigin ? false : (rule?.http2Origin ?? false),
          disabled: !publish,
        };
        if (rule) await ui.api.updateRule(rule.id, input);
        else await ui.api.createRule(input);
        ui.close();
        await ui.refresh();
      }}
    >
      <div className="stack tight-stack">
        <Heading level={3}>Hostname</Heading>
        <Text color="subtle">
          Multi-level subdomains may require Advanced Certificate Manager.{" "}
          <Link
            href="https://developers.cloudflare.com/ssl/edge-certificates/advanced-certificate-manager/"
            external
          >
            Learn more
          </Link>
        </Text>
      </div>
      {legacyZone && domains.length > 0 && (
        <Checkbox
          label="Use a hostname from an unnamed configured zone"
          checked={useFullHost}
          onCheckedChange={setUseFullHost}
        />
      )}
      {useFullHost ? (
        <ControlFirstTextField
          label="Hostname"
          value={fullHost}
          onChange={(event) => setFullHost(event.target.value)}
          hint="Use a hostname in the zone configured by ID. This does not onboard a Cloudflare for SaaS custom hostname."
          autoComplete="off"
          maxLength={253}
          required
        />
      ) : (
        <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
          <ControlFirstTextField
            label="Subdomain (optional)"
            value={subdomain}
            onChange={(event) => setSubdomain(event.target.value)}
            hint="For example www, blog or api. Leave blank to use the domain itself."
            autoComplete="off"
            maxLength={253}
          />
          <div className="stack tight-stack min-w-0">
            <ControlFirstField
              label="Domain"
              nativeLabel={false}
              description="Select a configured Cloudflare zone. Custom Cloudflare for SaaS hostnames are not managed here."
            >
              <Select
                value={domain || null}
                onValueChange={(value) => setDomain(String(value ?? ""))}
                placeholder="Select a domain"
                disabled={domains.length === 0}
              >
                {filtered.map((item) => (
                  <Select.Item key={item} value={item}>
                    {item}
                  </Select.Item>
                ))}
              </Select>
            </ControlFirstField>
            {domains.length > 5 && (
              <ControlFirstTextField
                label="Filter domains"
                value={filter}
                onChange={(event) => setFilter(event.target.value)}
                maxLength={253}
              />
            )}
          </div>
        </div>
      )}
      <div className="panel summary stack">
        <Text color="subtle" size="sm">
          Full hostname
        </Text>
        <code data-testid="hostname-preview">
          {hostname || "No hostname selected"}
        </code>
      </div>
      <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
        <ControlFirstTextField
          name="path"
          label="Path (optional)"
          defaultValue={rule?.path}
          hint="A Go regular expression matched against the request path, for example ^/blog."
          maxLength={512}
          autoComplete="off"
        />
        <ControlFirstTextField
          name="service"
          label="Service URL"
          defaultValue={rule?.service}
          hint={originHint}
          autoComplete="off"
          required
        />
      </div>
      <Checkbox
        label="Publish through the tunnel"
        checked={publish}
        onCheckedChange={setPublish}
      />
      <Heading level={3}>Additional application settings</Heading>
      <OriginHelp />
      {!rule &&
        !profileDefaults &&
        (defaultsError ? (
          <Banner
            type="danger"
            title="Couldn’t load profile hostname defaults"
            action={
              <Button
                appearance="secondary"
                onClick={() => {
                  setDefaultsError("");
                  setRetryDefaults((value) => value + 1);
                }}
              >
                Retry
              </Button>
            }
          >
            {defaultsError}
          </Banner>
        ) : (
          <LoadingPanel label="Loading profile hostname defaults…" />
        ))}
      {rule && (
        <div className="line">
          <Button
            appearance="secondary"
            onClick={() => {
              setValues({});
              setResetOrigin(true);
            }}
          >
            Use saved hostname defaults
          </Button>
          {resetOrigin && (
            <Text color="subtle" role="status">
              Origin overrides cleared in this form. Save to apply.
            </Text>
          )}
        </div>
      )}
      <OriginSections
        values={values}
        defaults={defaults}
        change={(key, value) =>
          setValues((current) => ({ ...current, [key]: value }))
        }
        access={
          canProtect ? (
            <>
              <Checkbox
                label="Protect with Access"
                description="Continue to the reviewed Access workflow instead of publishing directly. Applies to a new exact HTTP(S) hostname without a Path filter."
                checked={protect}
                onCheckedChange={setProtect}
              />
              <AccessInfo enabled />
            </>
          ) : (
            <AccessInfo host={host} enabled={ui.state.settings.accessSetup} />
          )
        }
      />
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
