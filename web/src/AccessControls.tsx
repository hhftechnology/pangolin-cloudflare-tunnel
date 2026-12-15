import { useEffect, useRef, useState } from "react";
import { Select } from "../yads/components/Select";
import type { Ui } from "./App";
import {
  errorText,
  type AccessAction,
  type AccessChangeInput,
  type AccessChangeResult,
  type AccessChangeReview,
  type AccessControls,
  type AccessPolicy,
  type Host,
} from "./api";
import {
  Banner,
  Button,
  Checkbox,
  Field,
  Form,
  Heading,
  LoadingPanel,
  StatusBadge,
  Text,
  TextField,
  field,
} from "./ui";

export type AccessControlTarget =
  { kind: "host"; host: Host } | { kind: "settings" } | { kind: "bulk" };

const bulkLimit = 10;
const actionTitle: Record<AccessAction, string> = {
  protect: "Apply Cloudflare Access",
  "bulk-protect": "Apply Access to reviewed hostnames",
  unpublish: "Unpublish and remove Access",
  "make-public": "Make public",
};

function PolicySelect({
  policies,
  selected,
}: {
  policies: AccessPolicy[];
  selected?: string;
}) {
  return (
    <Field label="Reusable Allow policy">
      <Select
        name="policyId"
        placeholder="Select an Allow policy"
        defaultValue={
          policies.some((policy) => policy.id === selected) ? selected : null
        }
        required
      >
        {policies.map(({ id, name }) => (
          <Select.Item key={id} value={id}>
            {name}
          </Select.Item>
        ))}
      </Select>
    </Field>
  );
}

export function AccessControlsEditor({
  ui,
  target,
}: {
  ui: Ui;
  target: AccessControlTarget;
}) {
  const host = target.kind === "host" ? target.host : undefined;
  const [controls, setControls] = useState<AccessControls>();
  const [controlsError, setControlsError] = useState("");
  const [policies, setPolicies] = useState<AccessPolicy[]>();
  const [policyError, setPolicyError] = useState("");
  const [retry, setRetry] = useState(0);
  const [action, setAction] = useState<AccessAction>();
  const [review, setReview] = useState<AccessChangeReview>();
  const [result, setResult] = useState<AccessChangeResult>();
  const [notice, setNotice] = useState("");
  const [applyError, setApplyError] = useState("");
  const [selection, setSelection] = useState<string[]>([]);
  const [search, setSearch] = useState("");
  const [visibleLimit, setVisibleLimit] = useState(30);
  const [policyId, setPolicyId] = useState<string>();
  const lifetime = useRef<AbortController | undefined>(undefined);
  const stage = useRef<HTMLHeadingElement>(null);
  const initiallyMounted = useRef(false);
  const needsPolicies = target.kind !== "host" || action === "protect";

  useEffect(() => {
    const controller = new AbortController();
    lifetime.current = controller;
    return () => {
      lifetime.current = undefined;
      controller.abort();
    };
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void ui.api.accessControls(controller.signal).then(
      (value) => {
        if (!controller.signal.aborted) setControls(value);
      },
      (e: unknown) => {
        if (!controller.signal.aborted) setControlsError(errorText(e));
      },
    );
    return () => controller.abort();
  }, [retry, ui.api]);

  useEffect(() => {
    if (!needsPolicies) return;
    const controller = new AbortController();
    void ui.api.accessPolicies(controller.signal).then(
      (value) => {
        if (!controller.signal.aborted) setPolicies(value);
      },
      (e: unknown) => {
        if (!controller.signal.aborted) setPolicyError(errorText(e));
      },
    );
    return () => controller.abort();
  }, [needsPolicies, retry, ui.api]);

  useEffect(() => {
    if (initiallyMounted.current) stage.current?.focus();
    initiallyMounted.current = true;
  }, [action, result, review]);

  if (ui.readOnly || !ui.state.settings.accessSetup) return null;
  const mode = host ? controls?.hostModes[host.hostname] : undefined;
  const resumeProtection = Boolean(
    host?.accessSourceBound &&
    host.accessManaged &&
    !host.accessVerified &&
    host.status !== "published" &&
    !host.accessAutomatic &&
    !host.accessRetirement,
  );

  function reload() {
    setControlsError("");
    setPolicyError("");
    setRetry((n) => n + 1);
  }

  async function preview(input: AccessChangeInput) {
    const signal = lifetime.current?.signal;
    if (!signal || signal.aborted) return;
    setApplyError("");
    try {
      const fresh = await ui.api.previewAccessChange(input, signal);
      if (!signal.aborted) {
        if (
          fresh.action !== input.action ||
          (input.hostname &&
            (fresh.entries.length !== 1 ||
              fresh.entries[0]?.hostname !== input.hostname)) ||
          (input.hostnames &&
            fresh.entries.some(
              (entry) => !input.hostnames?.includes(entry.hostname),
            ))
        )
          throw new Error(
            "The review did not match your selected action or hostnames. Nothing was applied.",
          );
        setReview(fresh);
      }
    } catch (e) {
      if (!signal.aborted) throw e;
    }
  }

  function savePolicy(data: FormData) {
    const chosen = field(data, "policyId");
    if (!policies?.some((policy) => policy.id === chosen))
      throw new Error("Select an eligible reusable Allow policy.");
    setPolicyId(chosen);
    return chosen;
  }

  async function apply(data: FormData) {
    const confirmation =
      review?.action === "make-public"
        ? String(data.get("confirmHostname") ?? "")
        : undefined;
    if (!review?.id) return;
    if (
      review.action === "make-public" &&
      (!host || confirmation !== host.hostname)
    )
      throw new Error(
        "Type the hostname exactly as shown to confirm public access.",
      );
    const signal = lifetime.current?.signal;
    if (!signal || signal.aborted) return;
    try {
      const outcome = await ui.api.applyAccessChange(review.id, confirmation);
      if (!signal.aborted) setResult(outcome);
    } catch (e) {
      if (!signal.aborted) {
        setReview(undefined);
        setApplyError(errorText(e));
      }
      return;
    } finally {
      if (!signal.aborted) await ui.refresh();
    }
  }

  async function setDefault(id: string) {
    const signal = lifetime.current?.signal;
    if (!signal || signal.aborted) return;
    const next = await ui.api.setAccessDefault(id);
    if (!signal.aborted) {
      setControls(next);
      setNotice(
        id
          ? "Auto-protect enabled. Existing hostnames were not changed."
          : "Auto-protect disabled. Existing Access applications were not changed.",
      );
      setPolicyId(id || undefined);
    }
  }

  async function toggleExclusion() {
    if (!host) return;
    const signal = lifetime.current?.signal;
    if (!signal || signal.aborted) return;
    const excluded = mode !== "exclude";
    const next = await ui.api.setAccessExclusion(host.hostname, excluded);
    if (!signal.aborted) {
      setControls(next);
      setNotice(
        excluded
          ? "Excluded from auto-protect. Current Access and publication were not changed."
          : "Now follows the tunnel default. Current Access and publication were not changed.",
      );
    }
  }

  const close = (
    <Button appearance="secondary" onClick={ui.close}>
      Close
    </Button>
  );
  const heading = (title: string) => (
    <Heading ref={stage} level={3} tabIndex={-1}>
      {title}
    </Heading>
  );

  if (controlsError) {
    return (
      <div className="stack">
        <Banner type="danger" title="Could not load Cloudflare Access controls">
          {controlsError}
        </Banner>
        <div className="line">
          {close}
          <Button onClick={reload}>Retry</Button>
        </div>
      </div>
    );
  }
  if (!controls)
    return <LoadingPanel label="Loading Cloudflare Access controls…" />;

  if (result) {
    const failed = result.entries.some((entry) => entry.status === "failed");
    return (
      <div className="stack">
        {heading("Cloudflare Access results")}
        {failed && (
          <Banner type="warning" title="Some hostnames could not be changed">
            Check each result before relying on protection.
          </Banner>
        )}
        <ul className="stack tight-stack">
          {result.entries.map((entry) => (
            <li key={entry.hostname} className="stack tight-stack">
              <div className="line">
                <strong>{entry.hostname}</strong>
                <StatusBadge tone={entry.status === "success" ? "good" : "bad"}>
                  {entry.status === "success" ? "Applied" : "Not applied"}
                </StatusBadge>
              </div>
              {entry.issue && (
                <Text color="subtle" size="sm">
                  {entry.issue}
                </Text>
              )}
            </li>
          ))}
        </ul>
        <div>{close}</div>
      </div>
    );
  }

  if (review) {
    const [first] = review.entries;
    const canApply = Boolean(
      review.id && review.entries.some((entry) => !entry.issue),
    );
    const makingPublic = review.action === "make-public";
    const withdrawing = review.action === "unpublish";
    const details = (
      <>
        {heading(actionTitle[review.action])}
        {makingPublic ? (
          <Banner type="warning" title="This removes Cloudflare Access">
            Once complete, anyone may reach the hostname without Cloudflare
            Access. Other independent origin or account rules may still restrict
            it.
          </Banner>
        ) : withdrawing ? (
          <Text color="subtle">
            The hostname is withdrawn before its managed Access application is
            removed. Automatic sync will not republish it.
          </Text>
        ) : (
          <Text color="subtle">
            Only eligible hostnames listed below will be changed. Entries marked
            held will be skipped.
          </Text>
        )}
        <ul className="stack tight-stack">
          {review.entries.map((entry) => (
            <li key={entry.hostname} className="stack tight-stack">
              <div className="line">
                <strong>{entry.hostname}</strong>
                <StatusBadge tone={entry.issue ? "wait" : "good"}>
                  {entry.issue ? "Held" : "Ready"}
                </StatusBadge>
              </div>
              {entry.policy && !makingPublic && !withdrawing && (
                <Text size="sm">Allow policy: {entry.policy}</Text>
              )}
              {entry.issue && (
                <Text color="subtle" size="sm">
                  {entry.issue}
                </Text>
              )}
            </li>
          ))}
        </ul>
        {review.expires && (
          <Text color="subtle" size="sm">
            Review expires at {new Date(review.expires).toLocaleTimeString()}.
          </Text>
        )}
      </>
    );
    if (!canApply) {
      return (
        <div className="stack">
          {details}
          <Text color="subtle">No eligible changes to apply.</Text>
          <div className="line">
            <Button appearance="secondary" onClick={() => setReview(undefined)}>
              Back
            </Button>
            {close}
          </div>
        </div>
      );
    }
    return (
      <Form
        key={"review-" + review.id}
        submit={actionTitle[review.action]}
        cancel={() => setReview(undefined)}
        destructive={withdrawing || makingPublic}
        action={apply}
      >
        {details}
        {makingPublic && (
          <TextField
            name="confirmHostname"
            label="Type the hostname to confirm"
            hint={first?.hostname ?? host?.hostname}
            autoComplete="off"
            required
          />
        )}
      </Form>
    );
  }

  const applyErrorView = applyError && (
    <Banner type="danger" title="Could not complete the reviewed Access change">
      {applyError} Review the hostname again before retrying.
    </Banner>
  );
  const noticeView = notice && <Banner type="success" title={notice} />;
  const defaultId = controls.defaultPolicyId;
  const filteredPolicies =
    (resumeProtection
      ? policies?.filter((policy) => policy.id === host?.accessPolicyId)
      : policies) ?? [];
  const policyLoad = policyError ? (
    <Banner type="danger" title="Could not load reusable Allow policies">
      {policyError}
      <div>
        <Button appearance="secondary" onClick={reload}>
          Retry policies
        </Button>
      </div>
    </Banner>
  ) : policies ? (
    filteredPolicies.length === 0 && (
      <Banner
        type="warning"
        title={
          resumeProtection
            ? "The previously selected Allow policy is no longer eligible"
            : "No eligible reusable Allow policies were found"
        }
      />
    )
  ) : (
    <LoadingPanel label="Loading reusable Allow policies…" />
  );

  if (target.kind === "settings") {
    return (
      <div className="stack">
        <Text color="subtle">
          This applies only to eligible future hostnames on the selected tunnel.
          To protect existing hostnames, review them in Services.
        </Text>
        <Text>
          {defaultId ? "Auto-protect is enabled." : "Auto-protect is off."}
        </Text>
        {noticeView}
        {policyLoad}
        {applyErrorView}
        {filteredPolicies.length > 0 ? (
          <Form
            key={defaultId || "default-off"}
            submit="Enable auto-protect"
            cancel={ui.close}
            action={async (data) => setDefault(savePolicy(data))}
            extra={(run, busy) =>
              defaultId && (
                <Button
                  appearance="secondary"
                  onClick={() => run(() => setDefault(""))}
                  disabled={busy}
                >
                  Turn off auto-protect
                </Button>
              )
            }
          >
            <PolicySelect
              policies={filteredPolicies}
              selected={policyId ?? defaultId}
            />
          </Form>
        ) : defaultId ? (
          <Form
            submit="Turn off auto-protect"
            cancel={ui.close}
            action={async () => setDefault("")}
          >
            <Text color="subtle">
              Turning off auto-protect does not remove existing protections.
            </Text>
          </Form>
        ) : (
          <div>{close}</div>
        )}
      </div>
    );
  }

  if (target.kind === "bulk") {
    const candidates = ui.state.status.hosts
      .filter(
        (row) =>
          row.status === "published" &&
          row.route === "live" &&
          !row.accessManaged &&
          !row.hostname.includes("*") &&
          !controls.hostModes[row.hostname],
      )
      .map((row) => row.hostname)
      .sort((a, b) => a.localeCompare(b));
    const filtered = candidates.filter((name) =>
      name.includes(search.trim().toLowerCase()),
    );
    const visible = filtered.slice(0, visibleLimit);
    return (
      <div className="stack">
        {policyLoad}
        {filteredPolicies.length > 0 &&
          (candidates.length ? (
            <Form
              key="bulk-protect"
              submit="Preview selected hostnames"
              cancel={ui.close}
              action={async (data) => {
                if (!selection.length)
                  throw new Error("Select at least one hostname.");
                await preview({
                  action: "bulk-protect",
                  hostnames: selection,
                  policyId: savePolicy(data),
                });
              }}
            >
              <Text color="subtle">
                Select up to {bulkLimit} existing hostnames for this tunnel. The
                review will recheck ownership and show which hosts can be
                protected.
              </Text>
              <PolicySelect
                policies={filteredPolicies}
                selected={policyId ?? defaultId}
              />
              <TextField
                label="Find hostnames to protect"
                name="search"
                type="search"
                value={search}
                onChange={(e) => {
                  setSearch(e.currentTarget.value);
                  setVisibleLimit(30);
                }}
              />
              <div className="bar">
                <Text size="sm" role="status">
                  {selection.length} of {bulkLimit} selected
                </Text>
                {visible.some((name) => !selection.includes(name)) &&
                  selection.length < bulkLimit && (
                    <Button
                      appearance="secondary"
                      onClick={() =>
                        setSelection((list) =>
                          [...new Set([...list, ...visible])].slice(
                            0,
                            bulkLimit,
                          ),
                        )
                      }
                    >
                      Select up to {bulkLimit} shown
                    </Button>
                  )}
                {selection.length > 0 && (
                  <Button
                    appearance="secondary"
                    onClick={() => setSelection([])}
                  >
                    Clear selection
                  </Button>
                )}
              </div>
              {filtered.length ? (
                <fieldset className="panel summary stack">
                  <legend>Existing hostnames</legend>
                  {visible.map((name) => {
                    const included = selection.includes(name);
                    return (
                      <label key={name} className="line tight">
                        <Checkbox
                          aria-label={name}
                          checked={included}
                          disabled={!included && selection.length >= bulkLimit}
                          onCheckedChange={(enabled) =>
                            setSelection((list) =>
                              enabled
                                ? [...list, name]
                                : list.filter((item) => item !== name),
                            )
                          }
                        />
                        {name}
                      </label>
                    );
                  })}
                  {visible.length < filtered.length && (
                    <div>
                      <Button
                        appearance="secondary"
                        onClick={() => setVisibleLimit((n) => n + 30)}
                      >
                        Show more hostnames
                      </Button>
                    </div>
                  )}
                </fieldset>
              ) : (
                <Text color="subtle">No hostnames match your search.</Text>
              )}
            </Form>
          ) : (
            <Text color="subtle">
              No eligible existing hostnames on this tunnel.
            </Text>
          ))}
        {(!filteredPolicies.length || !candidates.length) && <div>{close}</div>}
      </div>
    );
  }

  if (!host) return null;
  if (action) {
    return (
      <div className="stack">
        {applyErrorView}
        {action === "protect" && policyLoad}
        {(action !== "protect" || filteredPolicies.length > 0) && (
          <Form
            key={action}
            submit={
              action === "protect"
                ? "Preview protection"
                : "Preview " +
                  (action === "make-public" ? "public access" : "unpublish")
            }
            cancel={() => setAction(undefined)}
            action={async (data) =>
              preview({
                action,
                hostname: host.hostname,
                ...(action === "protect" ? { policyId: savePolicy(data) } : {}),
              })
            }
          >
            {heading(actionTitle[action])}
            <Text color="subtle">
              Review the planned change to <strong>{host.hostname}</strong>{" "}
              before applying it.
            </Text>
            {action === "protect" && (
              <PolicySelect
                policies={filteredPolicies}
                selected={policyId ?? host.accessPolicyId ?? defaultId}
              />
            )}
          </Form>
        )}
        {action === "protect" && !filteredPolicies.length && (
          <div>
            <Button appearance="secondary" onClick={() => setAction(undefined)}>
              Back
            </Button>
          </div>
        )}
      </div>
    );
  }

  if (host.accessRetirement) {
    return (
      <div className="stack">
        {heading("Access removal is in progress")}
        <Text weight="semibold">{host.hostname}</Text>
        <Text color="subtle">
          A previous removal attempt did not finish. Review the same action
          again, or keep this hostname unpublished.
        </Text>
        <div className="line">
          <Button appearance="secondary" onClick={() => setAction("unpublish")}>
            {host.accessRetirement === "unpublish"
              ? "Resume unpublishing"
              : "Keep unpublished and remove Access"}
          </Button>
          {host.accessRetirement === "make-public" && (
            <Button
              appearance="destructive"
              onClick={() => setAction("make-public")}
            >
              Review making public again
            </Button>
          )}
        </div>
        <div>{close}</div>
      </div>
    );
  }

  const live = host.route === "live" && host.status === "published";
  return (
    <div className="stack">
      {heading("Hostname protection")}
      <Text weight="semibold">{host.hostname}</Text>
      {noticeView}
      <Text>
        {mode === "unpublished"
          ? "Unpublished by Cloudflare Access controls. Normal sync will not republish this hostname."
          : mode === "public"
            ? "This hostname was explicitly set to public mode. Its current public reachability is not verified here."
            : host.accessManaged
              ? host.accessVerified
                ? "Managed Access is verified."
                : "Managed Access has not been verified."
              : "Cloudflare Access is not managed by this dashboard for this hostname. This does not mean it is public."}
      </Text>
      {mode !== "unpublished" && (
        <>
          <Text color="subtle">
            {mode === "exclude"
              ? "Excluded from the tunnel’s auto-protect setting."
              : mode === "public"
                ? "Public mode does not inherit auto-protect. Protect this hostname explicitly to change that."
                : "Follows the tunnel’s auto-protect setting."}
          </Text>
          {host.accessAutomatic && !host.accessVerified && (
            <Text color="subtle">
              Auto-protect has not verified this hostname. Check Activity for
              its status; automatic sync will recheck when eligible.
            </Text>
          )}
          {resumeProtection && (
            <div>
              <Button onClick={() => setAction("protect")}>
                Resume Access setup
              </Button>
            </div>
          )}
          {!host.accessManaged && live && (
            <div>
              <Button onClick={() => setAction("protect")}>
                Require Cloudflare Access
              </Button>
            </div>
          )}
          {mode !== "public" &&
            (host.accessManaged || live || mode === "exclude") && (
              <Form
                key={"exclude-" + mode}
                submit={
                  mode === "exclude"
                    ? "Follow tunnel default"
                    : "Exclude from auto-protect"
                }
                action={toggleExclusion}
              >
                <Text color="subtle">
                  Changing the auto-protect preference does not add or remove
                  this hostname’s current Access protection.
                </Text>
              </Form>
            )}
          {host.accessManaged &&
            !resumeProtection &&
            !(host.accessAutomatic && host.status !== "published") && (
              <section
                className="panel summary stack"
                aria-label="Remove managed Access"
              >
                <Heading level={4}>Remove managed Access</Heading>
                <Text color="subtle">
                  Review one hostname at a time. Neither action changes the
                  tunnel’s default rule.
                </Text>
                <div className="line">
                  <Button
                    appearance="secondary"
                    onClick={() => setAction("unpublish")}
                  >
                    Unpublish and remove Access
                  </Button>
                  <Button
                    appearance="destructive"
                    onClick={() => setAction("make-public")}
                  >
                    Make public
                  </Button>
                </div>
              </section>
            )}
        </>
      )}
      <div>{close}</div>
    </div>
  );
}
