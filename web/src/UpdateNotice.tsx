import { useEffect, useState } from "react";
import {
  startPolling,
  type Api,
  type ReleaseNotice,
  type Updates,
} from "./api";
import { Banner } from "./ui";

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
    <Banner
      type="info"
      title={"Manager update available: " + release.version}
      dismissLabel="Dismiss manager update"
      onDismiss={() => setDismissed(release.version)}
    >
      A published manager image is ready. Review the release notes before
      updating your Compose deployment.{" "}
      <a href={release.url} target="_blank" rel="noopener noreferrer">
        View release notes
      </a>
    </Banner>
  );
}
