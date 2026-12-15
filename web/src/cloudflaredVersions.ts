import type { Connection } from "./api";

type Version = {
  text: string;
  numbers: [number, number, number];
  stable: boolean;
};

function parseVersion(value: string): Version | undefined {
  // Calendar versions. Display custom builds without comparing them to stable.
  const match =
    /^v?(20\d{2})\.([1-9]|1[012])\.(0|[1-9]\d{0,4})([-+][A-Za-z0-9.-]{1,40})?$/.exec(
      value,
    );
  if (!match) return;
  const [, year, month, patch, suffix] = match;
  return {
    text: `${year}.${month}.${patch}${suffix ?? ""}`,
    numbers: [Number(year), Number(month), Number(patch)],
    stable: !suffix,
  };
}

function compare(a: Version, b: Version) {
  return (
    a.numbers[0] - b.numbers[0] ||
    a.numbers[1] - b.numbers[1] ||
    a.numbers[2] - b.numbers[2]
  );
}

export function cloudflaredVersions(
  connections: Connection[],
  latestVersion?: string,
) {
  const latest = latestVersion ? parseVersion(latestVersion) : undefined;
  const active = connections.filter((item) => !item.is_pending_reconnect);
  const seen = new Map<string, Version>();
  let incomplete = active.length === 0;
  for (const item of active) {
    const v = item.client_version
      ? parseVersion(item.client_version)
      : undefined;
    if (v) seen.set(v.text, v);
    if (!v?.stable) incomplete = true;
  }
  const versions = [...seen.values()].sort(
    (a, b) => compare(a, b) || a.text.localeCompare(b.text),
  );
  const behind = latest?.stable
    ? versions.filter((v) => v.stable && compare(v, latest) < 0)
    : [];
  return {
    reported: versions.map((v) => v.text),
    behind: behind.map((v) => v.text),
    incomplete,
  };
}
