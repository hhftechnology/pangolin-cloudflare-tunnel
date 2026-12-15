import { Link } from "../yads/components/Link";
import { Heading, Text } from "./ui";
import type { Connection, ReleaseNotice } from "./api";
import { cloudflaredVersions } from "./cloudflaredVersions";

const guide =
  "https://github.com/hhftechnology/pangolin-cloudflare-tunnel/blob/main/docs/cloudflared-updates.md";

export function CloudflaredUpdates({
  connections,
  latest,
}: {
  connections: Connection[];
  latest?: ReleaseNotice;
}) {
  const { reported, behind, incomplete } = cloudflaredVersions(
    connections,
    latest?.version,
  );
  return (
    <section
      className="panel stack connector-updates"
      aria-labelledby="cloudflared-connectors"
    >
      <Heading level={2} id="cloudflared-connectors">
        cloudflared connectors
      </Heading>
      {latest && behind.length > 0 && (
        <div className="connector-notice stack tight-stack">
          <Heading level={3} size="base">
            cloudflared update available
          </Heading>
          <Text color="subtle">
            Older versions reported: {behind.join(", ")}. Latest stable:{" "}
            {latest.version}. Review the release and update the affected
            connectors on their hosts.
          </Text>
        </div>
      )}
      <dl className="step-list">
        <div className="bar">
          <dt className="subtle">Version(s) on active connections</dt>
          <dd>{reported.join(", ") || "Not reported"}</dd>
        </div>
        <div className="bar">
          <dt className="subtle">Latest upstream stable</dt>
          <dd>
            {latest ? (
              <Link href={latest.url} external>
                {latest.version}
              </Link>
            ) : (
              "Not verified"
            )}
          </dd>
        </div>
      </dl>
      {reported.length > 0 && incomplete && (
        <Text color="subtle">
          Cloudflare did not report a comparable stable version for every active
          connection.
        </Text>
      )}
      <Text color="subtle">
        Cloudflare reports these versions; the dashboard does not install or
        restart cloudflared.{" "}
        <Link href={guide} external>
          Connector update and rollback guide
        </Link>
      </Text>
    </section>
  );
}
