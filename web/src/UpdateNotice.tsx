import { useEffect, useState } from "react";
import {
  startPolling,
  type Api,
  type ReleaseNotice,
  type Updates,
} from "./api";
import { Link } from "../yads/components/Link";
import { Button, Heading, Text } from "./ui";

const UPDATE_INTERVAL = 5 * 60 * 1000;

export function useUpdates(api: Api) {
  const [updates, setUpdates] = useState<Updates>();
  useEffect(() => {
    const lifetime = new AbortController();
    const stop = startPolling(async () => {
      const signal = AbortSignal.any([
        lifetime.signal,
        AbortSignal.timeout(10000),
      ]);
      try {
        const value = await api.updates(signal);
        if (!signal.aborted) setUpdates(value);
      } catch {
        if (!lifetime.signal.aborted) setUpdates(undefined);
      }
    }, UPDATE_INTERVAL);
    return () => {
      stop();
      lifetime.abort();
    };
  }, [api]);
  return updates;
}

export function ManagerUpdate({ release }: { release?: ReleaseNotice }) {
  const [dismissed, setDismissed] = useState<string>();
  if (!release || dismissed === release.version) return null;
  return (
    <section className="panel summary" aria-labelledby="manager-update-label">
      <div className="bar">
        <Heading id="manager-update-label" level={2}>
          {"Manager update available: " + release.version}
        </Heading>
        <Button
          appearance="ghost"
          aria-label="Dismiss manager update"
          onClick={() => setDismissed(release.version)}
        >
          Dismiss
        </Button>
      </div>
      <Text color="subtle">
        A published manager image is ready. Review the release notes before
        updating your Compose deployment.
      </Text>
      <Link href={release.url} external>
        View release notes
      </Link>
    </section>
  );
}
