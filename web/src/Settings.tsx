import type { ReactNode } from "react";
import type { Ui } from "./App";
import { Banner, Button, Heading, Text } from "./ui";

import { openAccessControls } from "./AccessDialogs";
import { DefaultHostnameOptions } from "./OriginOptions";

function Row({
  label,
  env,
  children,
}: {
  label: string;
  env: string;
  children: ReactNode;
}) {
  return (
    <div className="row setting">
      <dt>
        <strong>{label}</strong>
        {env && <code className="subtle small">{env}</code>}
      </dt>
      <dd>{children}</dd>
    </div>
  );
}

function ConfigValue({ value }: { value?: string }) {
  return value ? <code>{value}</code> : <Text color="subtle">Not set</Text>;
}

const yesNo = (v: boolean) => (v ? "On" : "Off");

export function Settings({ ui }: { ui: Ui }) {
  const s = ui.state.settings;
  return (
    <>
      <div className="heading">
        <Heading level={2}>Configuration</Heading>
        <Text color="subtle">
          {ui.managedProfile
            ? "Cloudflare account, tunnel, and zones come from the selected profile. Router and service options come from the deployment environment."
            : "Read from environment variables at startup. Change them in your compose file and restart the container."}{" "}
          The API token and dashboard password are never shown.
        </Text>
      </div>
      {s.warnings.length > 0 && !ui.dashboardIssue && (
        <Banner type="warning" title="Review configuration warnings">
          <ul className="changes">
            {[...new Set(s.warnings)].map((w) => (
              <li key={w}>{w}</li>
            ))}
          </ul>
        </Banner>
      )}
      {!ui.readOnly && s.accessSetup && (
        <section
          className="panel summary stack"
          aria-labelledby="default-access"
        >
          <Heading level={3} id="default-access">
            Default Cloudflare Access
          </Heading>
          <Text color="subtle">
            Protect newly discovered hostnames on the selected tunnel. Existing
            hostnames change only after a separate review in Services.
          </Text>
          <div>
            <Button
              appearance="secondary"
              onClick={() => openAccessControls(ui, { kind: "settings" })}
            >
              Configure auto-protect
            </Button>
          </div>
        </section>
      )}
      <DefaultHostnameOptions ui={ui} />
      <section className="panel" aria-labelledby="cf">
        <Heading level={3} id="cf" className="panel-head">
          Cloudflare
        </Heading>
        <dl>
          <Row
            label="Account"
            env={ui.managedProfile ? "" : "CLOUDFLARE_ACCOUNT_ID"}
          >
            <ConfigValue value={s.accountId} />
          </Row>
          <Row
            label="Tunnel"
            env={ui.managedProfile ? "" : "CLOUDFLARE_TUNNEL_ID"}
          >
            <ConfigValue value={s.tunnelId} />
          </Row>
          <Row label="DNS target" env="">
            <ConfigValue value={s.tunnelTarget} />
          </Row>
          <Row
            label="Zones"
            env={ui.managedProfile ? "" : "CLOUDFLARE_ZONE_IDS, DOMAIN_NAMES"}
          >
            {s.zones.map((z) => (
              <div key={z.id}>
                <code>{z.domain || "all hostnames"}</code>{" "}
                <span className="subtle small">{z.id}</span>
              </div>
            ))}
          </Row>
          <Row label="Replace existing DNS records" env="DNS_OVERWRITE">
            {yesNo(s.dnsOverwrite)}
          </Row>
          <Row label="Remove stale DNS records" env="ENABLE_DNS_CLEANUP">
            {yesNo(s.dnsCleanup)}
          </Row>
          <Row label="Dry run (record changes only)" env="DRY_RUN">
            {yesNo(s.dryRun)}
          </Row>
          <Row
            label="Hold automatic syncs that remove more than"
            env="SYNC_MAX_REMOVE_PERCENT"
          >
            {s.maxRemovePercent > 0
              ? s.maxRemovePercent + "% of hostnames"
              : "Off"}
          </Row>
        </dl>
      </section>
      <section className="panel" aria-labelledby="src">
        <Heading level={3} id="src" className="panel-head">
          {s.routerSource === "pangolin" ? "Pangolin" : "Traefik"}
        </Heading>
        <dl>
          <Row
            label="Router source"
            env={
              s.routerSource === "pangolin"
                ? "PANGOLIN_API_ENDPOINT"
                : "TRAEFIK_API_ENDPOINT"
            }
          >
            <ConfigValue value={s.routerEndpoint} />
          </Row>
          <Row label="Origin for every hostname" env="TRAEFIK_SERVICE_ENDPOINT">
            <ConfigValue value={s.serviceEndpoint} />
          </Row>
          <Row label="Entrypoints" env="TRAEFIK_ENTRYPOINTS">
            {s.entrypoints.length ? s.entrypoints.join(", ") : "All"}
          </Row>
          <Row label="Skip routers with TLS" env="SKIP_TLS_ROUTES">
            {yesNo(s.skipTLSRoutes)}
          </Row>
          <Row label="Skip origin certificate check" env="ORIGIN_NO_TLS_VERIFY">
            {yesNo(s.originNoTLSVerify)}
            {s.originNoTLSVerify && (
              <Text color="subtle" size="sm">
                Routes reach the origin without checking its certificate. Set
                ORIGIN_NO_TLS_VERIFY=false once the origin has a certificate
                Cloudflare can check.
              </Text>
            )}
          </Row>
          <Row label="Ignored hostnames" env="IGNORE_PATTERNS">
            {s.ignorePatterns.length
              ? s.ignorePatterns.map((p) => <code key={p}>{p} </code>)
              : "None"}
          </Row>
        </dl>
      </section>
      <section className="panel" aria-labelledby="svc">
        <Heading level={3} id="svc" className="panel-head">
          Service
        </Heading>
        <dl>
          <Row label="Check for changes every" env="POLL_INTERVAL">
            {duration(s.pollSeconds)}
          </Row>
          <Row label="Full resync every" env="RESYNC_INTERVAL">
            {s.resyncSeconds ? duration(s.resyncSeconds) : "Off"}
          </Row>
          <Row label="Settings saved to disk" env="DATA_DIR">
            {s.persistent ? "Yes" : "No, the data directory is not writable"}
          </Row>
          <Row label="Dashboard sign-in" env="DASHBOARD_AUTH">
            {s.authMode === "none"
              ? "Off, protect it with your own sign-in"
              : "Password"}
          </Row>
          <Row label="Version" env="">
            <ConfigValue value={s.version} />
          </Row>
        </dl>
      </section>
    </>
  );
}

/** "1 second", "90 seconds", "5 minutes" or "2 hours", always exact. */
export function duration(seconds: number) {
  const units: [number, string][] = [
    [3600, "hour"],
    [60, "minute"],
    [1, "second"],
  ];
  const [size, unit] = units.find(([size]) => seconds % size === 0) ?? [
    1,
    "second",
  ];
  const n = seconds / size;
  return n + " " + unit + (n === 1 ? "" : "s");
}
