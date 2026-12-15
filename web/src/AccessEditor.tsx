import { useEffect, useRef, useState } from "react";
import type { Ui } from "./App";
import {
  errorText,
  type AccessPolicy,
  type AccessPreview,
  type Host,
  type OriginOptions,
} from "./api";
import { Banner, Button, Field, Form, TextField, field } from "./ui";
import { Select } from "../yads/components/Select";

export function AccessEditor({
  ui,
  pending,
  draft,
}: {
  ui: Ui;
  pending?: Host;
  draft?: { hostname: string; service: string; originOptions?: OriginOptions };
}) {
  const [policies, setPolicies] = useState<AccessPolicy[]>();
  const [error, setError] = useState("");
  const [retry, setRetry] = useState(0);
  const [review, setReview] = useState<AccessPreview>();
  const [input, setInput] = useState({
    hostname: pending?.hostname ?? draft?.hostname ?? "",
    service: pending?.service ?? draft?.service ?? "",
    policyId: pending?.accessPolicyId ?? "",
  });

  const lifetime = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const controller = new AbortController();
    lifetime.current = controller;
    return () => {
      controller.abort();
      lifetime.current = undefined;
    };
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void ui.api
      .accessPolicies(controller.signal)
      .then((rows) => {
        if (!controller.signal.aborted) setPolicies(rows);
      })
      .catch((err) => {
        if (!controller.signal.aborted) setError(errorText(err));
      });
    return () => controller.abort();
  }, [ui.api, retry]);

  if (error || (policies && policies.length === 0)) {
    return (
      <div className="stack">
        <Banner
          type={error ? "danger" : "warning"}
          title={error || "No eligible reusable Allow policies were found"}
        />
        <p className="subtle">
          Create a reusable Cloudflare Allow policy with explicit email
          addresses or email domains, then refresh this list. This dashboard
          does not edit policies.
        </p>
        <div className="line">
          <Button appearance="secondary" onClick={ui.close}>
            Close
          </Button>
          <Button
            onClick={() => {
              setError("");
              setPolicies(undefined);
              setRetry((n) => n + 1);
            }}
          >
            Refresh policies
          </Button>
        </div>
      </div>
    );
  }
  if (!policies) return <p role="status">Loading reusable Allow policies…</p>;

  if (review) {
    return (
      <Form
        submit="Create Access app and publish"
        cancel={() => setReview(undefined)}
        action={async () => {
          const signal = lifetime.current?.signal;
          if (!signal || signal.aborted) return;
          try {
            // Applying is journaled server-side. Dismissing the editor must
            // not abort the write; only its UI effects belong to this modal.
            await ui.api.applyAccess(review.id);
          } catch (e) {
            if (signal.aborted) return;
            await ui.refresh();
            if (!signal.aborted) {
              setReview(undefined);
              throw e;
            }
            return;
          }
          if (!signal.aborted) ui.close();
        }}
      >
        <p>
          Protect <strong>{review.hostname}</strong> with{" "}
          <strong>{review.policy}</strong> before publishing it.
        </p>
        <p className="subtle">
          Origin: <code>{review.service}</code>. The tunnel will require a
          Cloudflare Access token for this application. If a check fails, the
          hostname stays on hold. Existing hostnames and policies will not
          change.
        </p>
        {review.tunedOrigin && (
          <p className="subtle">
            Includes the reviewed profile defaults and any origin overrides
            selected for this hostname.
          </p>
        )}
        <p className="subtle small">
          Review expires at {new Date(review.expires).toLocaleTimeString()}.
        </p>
      </Form>
    );
  }

  return (
    <Form
      submit="Preview protection"
      cancel={ui.close}
      action={async (data) => {
        const next = {
          hostname: field(data, "hostname"),
          service: field(data, "service"),
          policyId: field(data, "policyId"),
        };
        if (!policies.some((p) => p.id === next.policyId)) {
          throw new Error("Select an eligible reusable Allow policy.");
        }
        const signal = lifetime.current?.signal;
        if (!signal || signal.aborted) return;
        setInput(next);
        try {
          const preview = await ui.api.previewAccess(
            next.hostname,
            next.service,
            next.policyId,
            signal,
            draft?.originOptions,
          );
          if (!signal.aborted) setReview(preview);
        } catch (e) {
          if (!signal.aborted) throw e;
        }
      }}
    >
      <p className="subtle">
        Cloudflare Access is set up only for a new exact hostname. Continue an
        interrupted setup with the same origin and policy.
      </p>
      <TextField
        name="hostname"
        label="New hostname"
        defaultValue={input.hostname}
        readOnly={!!pending}
        hint="For example, app.example.com."
        autoComplete="off"
        required
      />
      <TextField
        name="service"
        type="url"
        label="HTTP(S) origin"
        defaultValue={input.service}
        readOnly={!!pending}
        hint="For example, http://app:8080."
        autoComplete="off"
        required
      />
      <Field label="Reusable Allow policy">
        <Select
          name="policyId"
          placeholder="Select an Allow policy"
          defaultValue={input.policyId || null}
          required
        >
          {policies
            .filter((p) => !pending || p.id === pending.accessPolicyId)
            .map((p) => (
              <Select.Item key={p.id} value={p.id}>
                {p.name}
              </Select.Item>
            ))}
        </Select>
      </Field>
    </Form>
  );
}
