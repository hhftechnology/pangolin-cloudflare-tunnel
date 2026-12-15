import type { Connection, ReleaseNotice } from "./api";
import { cloudflaredVersions } from "./cloudflaredVersions";
import { Banner } from "./ui";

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
      <h2 id="cloudflared-connectors">cloudflared connectors</h2>
      {latest && behind.length > 0 && (
        <Banner type="warning" title="cloudflared update available">
          Older versions reported: {behind.join(", ")}. Latest stable:{" "}
          {latest.version}. Review the release and update the affected
          connectors on their hosts.
        </Banner>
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
              <a href={latest.url} target="_blank" rel="noopener noreferrer">
                {latest.version}
              </a>
            ) : (
              "Not verified"
            )}
          </dd>
        </div>
      </dl>
      {reported.length > 0 && incomplete && (
        <p className="subtle">
          Cloudflare did not report a comparable stable version for every active
          connection.
        </p>
      )}
      <p className="subtle">
        Cloudflare reports these versions; the dashboard does not install or
        restart cloudflared.{" "}
        <a href={guide} target="_blank" rel="noopener noreferrer">
          Connector update and rollback guide
        </a>
      </p>
    </section>
  );
}
