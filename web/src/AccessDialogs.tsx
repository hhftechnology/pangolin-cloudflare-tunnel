import { Component, lazy, Suspense, type ReactNode } from "react";
import type { Ui } from "./App";
import type { Host, OriginOptions } from "./api";
import type { AccessControlTarget } from "./AccessControls";
import { Banner, Button, LoadingPanel } from "./ui";

const AccessEditor = lazy(() =>
  import("./AccessEditor").then((module) => ({ default: module.AccessEditor })),
);

class AccessDialogBoundary extends Component<
  { children: ReactNode; close: () => void },
  { failed: boolean }
> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <div className="stack">
        <Banner type="danger" title="Access setup could not be loaded" />
        <p>
          Reload to try again, or close this dialog to keep using the dashboard.
        </p>
        <div className="line">
          <Button appearance="secondary" onClick={this.props.close}>
            Close setup
          </Button>
          <Button onClick={() => window.location.reload()}>Reload page</Button>
        </div>
      </div>
    );
  }
}

export function openAccessEditor(
  ui: Ui,
  pending?: Host,
  draft?: { hostname: string; service: string; originOptions?: OriginOptions },
) {
  ui.showScoped(
    pending ? "Resume protected hostname" : "Protect a new hostname",
    (close) => (
      <AccessDialogBoundary close={close}>
        <Suspense fallback={<LoadingPanel label="Loading Access setup…" />}>
          <AccessEditor ui={{ ...ui, close }} pending={pending} draft={draft} />
        </Suspense>
      </AccessDialogBoundary>
    ),
  );
}

const AccessControlsEditor = lazy(() =>
  import("./AccessControls").then((module) => ({
    default: module.AccessControlsEditor,
  })),
);

export function openAccessControls(ui: Ui, target: AccessControlTarget) {
  const title =
    target.kind === "host"
      ? "Cloudflare Access"
      : target.kind === "bulk"
        ? "Review bulk Access"
        : "Default Cloudflare Access";
  ui.showScoped(title, (close) => (
    <AccessDialogBoundary close={close}>
      <Suspense fallback={<LoadingPanel label="Loading Cloudflare Access…" />}>
        <AccessControlsEditor ui={{ ...ui, close }} target={target} />
      </Suspense>
    </AccessDialogBoundary>
  ));
}
