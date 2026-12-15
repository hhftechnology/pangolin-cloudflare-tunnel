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
import { Checkbox } from "../yads/components/Checkbox";
import { Icon } from "../yads/components/Icon";
import { Heading } from "../yads/components/Text";
import { Skeleton } from "../yads/components/Skeleton";
import { Badge } from "../yads/components/Badge";
import { Table } from "../yads/components/Table";
import { cn } from "../yads/lib/cn";
import { focusRing } from "../yads/lib/focus";
import { errorText } from "./api";
import type { Page } from "./App";

export {
  Button,
  Input,
  Field,
  Banner,
  Badge,
  Checkbox,
  Icon,
  Heading,
  Skeleton,
};
import { Text } from "../yads/components/Text";
export { Text };
export { Dialog } from "../yads/components/Dialog";
export { Table };

/**
 * The frame YADS asks for around a composed table: a labelled, focusable
 * region that scrolls sideways on narrow screens and isolates the sticky head.
 */
export function TableFrame({
  label,
  className,
  tableClassName,
  children,
}: {
  label: string;
  className?: string;
  /** In children mode the widths are the caller's, minimum included. */
  tableClassName?: string;
  children: ReactNode;
}) {
  return (
    <div
      tabIndex={0}
      role="region"
      aria-label={label}
      className={cn(
        "isolate overflow-x-auto rounded-lg border border-surface-border bg-surface-background-primary",
        focusRing,
        className,
      )}
    >
      <table
        className={cn(
          "w-full table-fixed border-separate border-spacing-0 font-sans",
          tableClassName,
        )}
      >
        <caption className="sr-only">{label}</caption>
        {children}
      </table>
    </div>
  );
}

export function Brand() {
  return (
    <div className="brand line">
      <img src="/favicon.svg" width="40" height="22" alt="" />
      <Text render={<span />} weight="semibold">
        Pangolin Tunnel
      </Text>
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

// Use YADS's composable Field slots for editors that put help below
// the control. The same label, description and validation wiring stays intact.
export function ControlFirstField({
  label,
  description,
  children,
  nativeLabel = true,
}: Pick<
  ComponentProps<typeof Field>,
  "label" | "description" | "children" | "nativeLabel"
>) {
  return (
    <Field.Root className="flex min-w-0 w-full flex-col gap-2 font-sans">
      <Field.Label
        nativeLabel={nativeLabel}
        render={nativeLabel ? undefined : <div />}
        className="text-base font-semibold text-content-emphasized"
      >
        {label}
      </Field.Label>
      {children}
      {description != null && (
        <Field.Description className="text-sm text-content-subtle [overflow-wrap:anywhere]">
          {description}
        </Field.Description>
      )}
      <Field.Error className="text-sm italic text-content-danger" />
    </Field.Root>
  );
}

export function ControlFirstTextField({
  label,
  hint,
  ...props
}: ComponentProps<typeof Input> & { label: string; hint?: ReactNode }) {
  return (
    <ControlFirstField label={label} description={hint}>
      <Input {...props} />
    </ControlFirstField>
  );
}

export function TextField({
  label,
  hint,
  ...props
}: ComponentProps<typeof Input> & { label: string; hint?: ReactNode }) {
  return (
    <Field label={label} description={hint}>
      <Input {...props} />
    </Field>
  );
}

export function LoadingPanel({
  label = "Loading…",
  children,
}: {
  label?: string;
  children?: ReactNode;
}) {
  return (
    <div>
      <span role="status" className="sr-only">
        {label}
      </span>
      <div aria-busy="true" aria-hidden="true">
        {children ?? (
          <div className="panel summary">
            <Skeleton.Text size="lg" className="max-w-40" />
            <Skeleton.Text appearance="subtle" className="max-w-72" />
            <Skeleton.Text appearance="subtle" className="max-w-56" />
          </div>
        )}
      </div>
    </div>
  );
}

export function PageSkeleton({ page }: { page: Exclude<Page, "Traffic"> }) {
  return (
    <LoadingPanel label={"Loading " + page.toLowerCase() + "…"}>
      <div className="stack">
        <div>
          <Skeleton.Text size="xl" className="max-w-48" />
          <Skeleton.Text appearance="subtle" className="max-w-96" />
        </div>
        {page === "Dashboard" ? (
          <div className="metrics">
            {[0, 1, 2].map((n) => (
              <div className="panel metric" key={n}>
                <Skeleton.Text size="sm" className="max-w-28" />
                <Skeleton.Text size="xl" className="max-w-44" />
                <Skeleton.Text appearance="subtle" className="max-w-36" />
              </div>
            ))}
          </div>
        ) : (
          <div className="panel">
            {[0, 1, 2].map((n) => (
              <div className="row bar" key={n}>
                <div className="w-44 max-w-full">
                  <Skeleton.Text className="max-w-36" />
                  <Skeleton.Text size="sm" appearance="subtle" />
                </div>
                <Skeleton className="h-6 w-20 max-w-full" />
              </div>
            ))}
          </div>
        )}
      </div>
    </LoadingPanel>
  );
}

type FormProps = {
  children: ReactNode;
  submit: string;
  action: (data: FormData) => Promise<void>;
  destructive?: boolean;
  cancel?: () => void;
  cancelRef?: React.Ref<HTMLButtonElement>;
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
  cancelRef,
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
      {error && (
        <Banner type="danger" title="Couldn’t complete the action">
          {error}
        </Banner>
      )}
      <div className="bar form-actions">
        <div className="line">{extra?.((task) => void run(task), busy)}</div>
        <div className="line">
          {cancel && (
            <Button
              ref={cancelRef}
              appearance="secondary"
              onClick={cancel}
              disabled={busy}
            >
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
        <Icon icon={Server} />
        <span />
        <Icon icon={Network} />
        <span />
        <Icon icon={Cloud} />
      </div>
      <Heading level={2}>{title}</Heading>
      {children}
    </div>
  );
}

export function Warning({ children }: { children: ReactNode }) {
  return (
    <p className="line tight warn-text">
      <Icon icon={TriangleAlert} size="small" />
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
