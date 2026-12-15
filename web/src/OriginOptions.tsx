import { useEffect, useId, useState, type ReactNode } from "react";
import { Accordion } from "../yads/components/Accordion";
import { Select } from "../yads/components/Select";
import { Link } from "../yads/components/Link";
import type { Ui } from "./App";
import { errorText, type HostnameDefaults, type OriginOptions } from "./api";
import {
  Badge,
  Banner,
  Button,
  ControlFirstField,
  Form,
  Heading,
  LoadingPanel,
  Checkbox,
  Text,
  ControlFirstTextField,
} from "./ui";

type TextOption = "httpHostHeader" | "originServerName" | "caPool";
type NumberOption =
  | "tlsTimeout"
  | "connectTimeout"
  | "keepAliveTimeout"
  | "keepAliveConnections"
  | "tcpKeepAlive";
type SwitchOption =
  | "disableChunkedEncoding"
  | "noTLSVerify"
  | "matchSNItoHost"
  | "http2Origin"
  | "noHappyEyeballs";

export type OriginDraft = Omit<OriginOptions, NumberOption> &
  Partial<Record<NumberOption, number | string>>;

type Change = <K extends keyof OriginDraft>(
  key: K,
  value: OriginDraft[K],
) => void;

const sections: Record<"http" | "tls" | "connection", (keyof OriginOptions)[]> =
  {
    http: ["httpHostHeader", "disableChunkedEncoding"],
    tls: [
      "originServerName",
      "caPool",
      "tlsTimeout",
      "noTLSVerify",
      "matchSNItoHost",
      "http2Origin",
    ],
    connection: [
      "connectTimeout",
      "keepAliveTimeout",
      "keepAliveConnections",
      "tcpKeepAlive",
      "proxyType",
      "noHappyEyeballs",
    ],
  };

export function compactOptions(draft: OriginDraft): OriginOptions | undefined {
  const {
    tlsTimeout,
    connectTimeout,
    keepAliveTimeout,
    keepAliveConnections,
    tcpKeepAlive,
    ...other
  } = draft;
  const options: OriginOptions = other;
  for (const key of Object.keys(options) as (keyof OriginOptions)[]) {
    if (options[key] === undefined) delete options[key];
  }
  const numeric = {
    tlsTimeout,
    connectTimeout,
    keepAliveTimeout,
    keepAliveConnections,
    tcpKeepAlive,
  };
  for (const key of Object.keys(numeric) as NumberOption[]) {
    const value = numeric[key];
    if (value === undefined || value === "") continue;
    const count = key === "keepAliveConnections";
    const min = count ? 0 : 1;
    const max = count ? 10000 : 86400;
    const parsed = Number(value);
    if (
      !/^\d+$/.test(String(value)) ||
      !Number.isInteger(parsed) ||
      parsed < min ||
      parsed > max
    ) {
      throw new Error(
        count
          ? "Keep-Alive Connections must be a whole number from 0 to 10000."
          : "Timeouts and intervals must be whole seconds from 1 to 86400.",
      );
    }
    options[key] = parsed;
  }
  return Object.keys(options).length ? options : undefined;
}

export function OriginSections({
  values,
  change,
  access,
  defaults = {},
  headingLevel = 4,
}: {
  values: OriginDraft;
  change: Change;
  access?: ReactNode;
  defaults?: OriginOptions;
  headingLevel?: 3 | 4;
}) {
  const text = (
    key: TextOption,
    label: string,
    hint: string,
    sample: string,
  ) => (
    <ControlFirstTextField
      label={label}
      hint={
        <>
          {hint} For example <code>{sample}</code>
        </>
      }
      maxLength={key === "caPool" ? 512 : 253}
      autoComplete="off"
      value={values[key] ?? defaults[key] ?? ""}
      onChange={(event) =>
        change(
          key,
          event.target.value === "" && defaults[key] === undefined
            ? undefined
            : event.target.value,
        )
      }
    />
  );
  const number = (
    key: NumberOption,
    label: string,
    hint: string,
    sample: string,
  ) => {
    return (
      <ControlFirstTextField
        label={label}
        hint={
          hint + " Leave blank to use " + String(defaults[key] ?? sample) + "."
        }
        type="text"
        inputMode="numeric"
        maxLength={5}
        value={values[key] ?? ""}
        onChange={(event) => change(key, event.target.value || undefined)}
      />
    );
  };
  const toggle = (
    key: SwitchOption,
    label: string,
    description: string,
    fallback = defaults[key] ?? false,
  ) => (
    <Checkbox
      label={label}
      description={description}
      checked={values[key] ?? fallback}
      onCheckedChange={(checked) => change(key, checked)}
    />
  );
  const title = (
    section: keyof typeof sections,
    name: string,
    description: string,
  ) => {
    const count = sections[section].filter(
      (key) =>
        values[key] !== undefined &&
        (values[key] !== "" || key === "proxyType"),
    ).length;
    return (
      <Accordion.Trigger data-origin-section={name}>
        <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
          <span>{name}</span>
          <Text render={<span />} color="subtle" size="sm">
            {description}
          </Text>
          <Badge color={count ? "blue" : "neutral"}>
            {count ? count + " customized" : "Using defaults"}
          </Badge>
        </span>
      </Accordion.Trigger>
    );
  };
  const disablesVerification = values.noTLSVerify ?? defaults.noTLSVerify;
  return (
    <Accordion
      multiple
      headingLevel={headingLevel}
      aria-label="Additional application settings"
    >
      <Accordion.Item value="http">
        {title("http", "HTTP", "Host header, encoding")}
        <Accordion.Panel contentClassName="stack" keepMounted>
          {text(
            "httpHostHeader",
            "HTTP Host Header",
            "Override the Host header Cloudflare sends to your origin.",
            "app.example.com",
          )}
          {toggle(
            "disableChunkedEncoding",
            "Disable chunked encoding",
            "Send HTTP/1.1 requests without chunked transfer encoding.",
          )}
        </Accordion.Panel>
      </Accordion.Item>
      <Accordion.Item value="tls">
        {title("tls", "TLS", "Origin TLS and certificate verification")}
        <Accordion.Panel contentClassName="stack" keepMounted>
          {text(
            "originServerName",
            "Origin Server Name",
            "The hostname expected on the origin certificate.",
            "app.example.com",
          )}
          {text(
            "caPool",
            "CA Pool",
            "Absolute path to a .pem or .crt bundle on every cloudflared connector, not on this dashboard.",
            "/etc/cloudflared/origin-ca.pem",
          )}
          {number(
            "tlsTimeout",
            "TLS Timeout",
            "Seconds to wait for the TLS handshake at the origin.",
            "10",
          )}
          {toggle(
            "noTLSVerify",
            "Disable TLS certificate verification",
            "Leave verification enabled when possible. Use CA Pool for a private CA.",
          )}
          {disablesVerification && (
            <Banner
              type="warning"
              title="The connector will not verify the origin certificate"
            >
              It will accept any certificate the origin presents.
            </Banner>
          )}
          {toggle(
            "matchSNItoHost",
            "Match SNI to host",
            "Send the incoming Host as SNI; it takes precedence over Origin Server Name.",
          )}
          {toggle(
            "http2Origin",
            "Use HTTP/2 to origin",
            "Requires an HTTPS origin.",
          )}
        </Accordion.Panel>
      </Accordion.Item>
      <Accordion.Item value="connection">
        {title("connection", "Connection", "Timeouts, keep-alive, proxy mode")}
        <Accordion.Panel contentClassName="stack" keepMounted>
          <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
            {number(
              "connectTimeout",
              "Connect Timeout",
              "Seconds to establish a TCP connection.",
              "30",
            )}
            {number(
              "keepAliveTimeout",
              "Keep-Alive Timeout",
              "Seconds an idle keep-alive connection stays open.",
              "90",
            )}
            {number(
              "keepAliveConnections",
              "Keep-Alive Connections",
              "Maximum number of idle connections to the origin.",
              "100",
            )}
            {number(
              "tcpKeepAlive",
              "TCP Keep-Alive Interval",
              "Seconds between TCP keep-alive probes.",
              "30",
            )}
          </div>
          <div className="grid min-w-0 items-start gap-4 sm:grid-cols-2">
            <ControlFirstField
              label="Proxy Type"
              nativeLabel={false}
              description="Use SOCKS for compatible non-HTTP protocols."
            >
              <Select
                value={
                  (values.proxyType ?? defaults.proxyType) === "socks"
                    ? "socks"
                    : "regular"
                }
                onValueChange={(mode) =>
                  change("proxyType", mode === "socks" ? mode : "")
                }
              >
                <Select.Item value="regular">Regular HTTP/HTTPS</Select.Item>
                <Select.Item value="socks">SOCKS</Select.Item>
              </Select>
            </ControlFirstField>
          </div>
          {toggle(
            "noHappyEyeballs",
            "Disable Happy Eyeballs",
            "Turn off the fast IPv4/IPv6 fallback.",
          )}
        </Accordion.Panel>
      </Accordion.Item>
      {access && (
        <Accordion.Item value="access">
          <Accordion.Trigger data-origin-section="Access">
            <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
              <span>Access</span>
              <Text render={<span />} color="subtle" size="sm">
                Validate the Access JWT at the tunnel
              </Text>
            </span>
          </Accordion.Trigger>
          <Accordion.Panel contentClassName="stack" keepMounted>
            {access}
          </Accordion.Panel>
        </Accordion.Item>
      )}
    </Accordion>
  );
}

export function OriginHelp() {
  return (
    <Text color="subtle">
      Customize how Cloudflare connects to your origin.{" "}
      <Link
        href="https://developers.cloudflare.com/tunnel/reference/origin-parameters/"
        external
      >
        View origin settings docs
      </Link>
    </Text>
  );
}

export function DefaultHostnameOptions({ ui }: { ui: Ui }) {
  const title = useId();
  const [result, setResult] = useState<HostnameDefaults>();
  const [issue, setIssue] = useState("");
  const [retry, setRetry] = useState(0);
  const [editing, setEditing] = useState(false);
  const readOnly =
    ui.readOnly ||
    !ui.state.settings.persistent ||
    ui.state.settings.dryRun ||
    ui.state.settings.authMode !== "password";

  useEffect(() => {
    const controller = new AbortController();
    void ui.api
      .hostnameDefaults(controller.signal)
      .then((value) => {
        if (!controller.signal.aborted) setResult(value);
      })
      .catch((error) => {
        if (!controller.signal.aborted) setIssue(errorText(error));
      });
    return () => controller.abort();
  }, [ui.api, retry]);

  return (
    <section className="panel summary stack" aria-labelledby={title}>
      <div className="bar">
        <Heading id={title} level={3}>
          Default hostname options
        </Heading>
        {result && !editing && !readOnly && (
          <Button appearance="secondary" onClick={() => setEditing(true)}>
            Edit hostname defaults
          </Button>
        )}
      </div>
      <Text color="subtle">
        Applies to new hostnames in this tunnel profile. Changing defaults does
        not rewrite existing routes or Cloudflare Access policy.
      </Text>
      {readOnly && (
        <Text color="subtle" size="sm">
          Editing requires an active profile, password sign-in, and persistent
          live configuration.
        </Text>
      )}
      {!result && !issue && <LoadingPanel label="Loading hostname defaults…" />}
      {issue && (
        <Banner
          type="danger"
          title="Couldn’t load hostname defaults"
          action={
            <Button
              appearance="secondary"
              onClick={() => {
                setIssue("");
                setRetry((value) => value + 1);
              }}
            >
              Retry
            </Button>
          }
        >
          {issue}
        </Banner>
      )}
      {result &&
        (editing ? (
          <DefaultHostnameOptionsForm
            initial={result.originOptions}
            close={() => setEditing(false)}
            save={async (values) => {
              setResult(await ui.api.setHostnameDefaults(values));
              setEditing(false);
            }}
          />
        ) : (
          <Text>
            {result.originOptions && Object.keys(result.originOptions).length
              ? "Customized for this profile"
              : "Using tunnel defaults"}
          </Text>
        ))}
    </section>
  );
}

function DefaultHostnameOptionsForm({
  initial,
  save,
  close,
}: {
  initial?: OriginOptions;
  save: (options?: OriginOptions) => Promise<void>;
  close: () => void;
}) {
  const [values, setValues] = useState<OriginDraft>(initial ?? {});
  return (
    <Form
      submit="Save hostname defaults"
      cancel={close}
      action={async () => save(compactOptions(values))}
      extra={(_, busy) => (
        <Button
          appearance="secondary"
          disabled={busy}
          onClick={() => setValues({})}
        >
          Clear custom options
        </Button>
      )}
    >
      <OriginHelp />
      <OriginSections
        values={values}
        change={(key, value) =>
          setValues((current) => ({ ...current, [key]: value }))
        }
      />
    </Form>
  );
}
