import {
  useEffect,
  useRef,
  useState,
  type ComponentProps,
  type ReactNode,
} from "react";
import {
  CircleCheck,
  CircleMinus,
  CircleX,
  Clock3,
  Network,
  Server,
  Cloud,
  TriangleAlert,
  type LucideIcon,
} from "lucide-react";
import { Button } from "../yads/components/Button";
import { Input } from "../yads/components/Input";
import { Field } from "../yads/components/Field";
import { Banner } from "../yads/components/Banner";
import { Badge } from "../yads/components/Badge";
import { errorText } from "./api";

export { Button, Input, Field, Banner, Badge };
export { Dialog } from "../yads/components/Dialog";
export { Switch } from "../yads/components/Switch";

export function Brand() {
  return (
    <div className="brand line">
      <img src="/favicon.svg" width="40" height="22" alt="" />
      <span>Pangolin Tunnel</span>
    </div>
  );
}

type Tone = "good" | "bad" | "wait" | "off";
type BadgeColor = ComponentProps<typeof Badge>["color"];
const tones: Record<Tone, [BadgeColor, LucideIcon]> = {
  good: ["emerald", CircleCheck],
  bad: ["red", CircleX],
  wait: ["amber", Clock3],
  off: ["neutral", CircleMinus],
};

export function StatusBadge({
  tone,
  children,
}: {
  tone: Tone;
  children: ReactNode;
}) {
  const [color, icon] = tones[tone];
  return (
    <Badge color={color} startIcon={icon}>
      {children}
    </Badge>
  );
}

export function TextField({
  label,
  hint,
  ...props
}: ComponentProps<typeof Input> & { label: string; hint?: string }) {
  return (
    <Field label={label} description={hint}>
      <Input {...props} />
    </Field>
  );
}

type FormProps = {
  children: ReactNode;
  submit: string;
  action: (data: FormData) => Promise<void>;
  destructive?: boolean;
  cancel?: () => void;
  // A second action beside the form's own, such as a reset. It shares the
  // form's busy state and error banner, so a click can't run twice and a
  // failure is shown instead of lost.
  extra?: (
    run: (task: () => Promise<void>) => void,
    busy: boolean,
  ) => ReactNode;
};

export function Form({
  children,
  submit,
  action,
  cancel,
  destructive,
  extra,
}: FormProps) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  async function run(task: () => Promise<void>) {
    if (busy) return;
    setError("");
    setBusy(true);
    try {
      await task();
    } catch (e) {
      if (mounted.current) setError(errorText(e));
    } finally {
      if (mounted.current) setBusy(false);
    }
  }
  return (
    <form
      className="stack"
      onSubmit={async (event) => {
        event.preventDefault();
        if (!event.currentTarget.reportValidity()) return;
        const data = new FormData(event.currentTarget);
        await run(() => action(data));
      }}
    >
      {children}
      {error && <Banner type="danger" title={error} />}
      <div className="bar form-actions">
        <div className="line">{extra?.((task) => void run(task), busy)}</div>
        <div className="line">
          {cancel && (
            <Button appearance="secondary" onClick={cancel} disabled={busy}>
              Cancel
            </Button>
          )}
          <Button
            type="submit"
            appearance={destructive ? "destructive" : "primary"}
            disabled={busy}
          >
            {busy ? "Working…" : submit}
          </Button>
        </div>
      </div>
    </form>
  );
}

export const field = (data: FormData, key: string) =>
  String(data.get(key) ?? "").trim();
export const checked = (data: FormData, key: string) => data.get(key) === "on";

export function Empty({
  title,
  children,
}: {
  title: string;
  children: ReactNode;
}) {
  return (
    <div className="empty stack">
      <div className="schematic" aria-hidden="true">
        <Server />
        <span />
        <Network />
        <span />
        <Cloud />
      </div>
      <h2>{title}</h2>
      {children}
    </div>
  );
}

export function Warning({ children }: { children: ReactNode }) {
  return (
    <p className="line tight warn-text">
      <TriangleAlert size={14} />
      {children}
    </p>
  );
}

export function plural(n: number, word: string) {
  return n + " " + word + (n === 1 ? "" : "s");
}

const units: [Intl.RelativeTimeFormatUnit, number][] = [
  ["day", 86400],
  ["hour", 3600],
  ["minute", 60],
  ["second", 1],
];
const relative = new Intl.RelativeTimeFormat("en", { numeric: "auto" });

/** "2 minutes ago", or "never" for Go's zero time. */
export function ago(iso: string | undefined, now = Date.now()) {
  if (!iso || iso.startsWith("0001-")) return "never";
  const seconds = Math.round((new Date(iso).getTime() - now) / 1000);
  for (const [unit, size] of units) {
    if (Math.abs(seconds) >= size || unit === "second")
      return relative.format(Math.round(seconds / size), unit);
  }
  return "";
}

export function when(iso: string) {
  return new Date(iso).toLocaleString(undefined, {
    dateStyle: "medium",
    timeStyle: "short",
  });
}
