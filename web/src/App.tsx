import {
  Activity as KeepMounted,
  Component,
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  Activity as ActivityIcon,
  Boxes,
  ChartNoAxesCombined,
  LayoutDashboard,
  LogOut,
  Moon,
  RefreshCw,
  Settings as SettingsIcon,
  Sun,
} from "lucide-react";
import {
  client,
  errorText,
  startPolling,
  type Api,
  type Session,
  type State,
  type Updates,
  type TunnelProfiles,
} from "./api";
import {
  Banner,
  Brand,
  Button,
  Dialog,
  Form,
  TextField,
  StatusBadge,
  Heading,
  LoadingPanel,
  PageSkeleton,
  Text,
} from "./ui";
import { AlertDialog } from "../yads/components/AlertDialog";
import { AppShell } from "../yads/components/AppShell";
import { MobileNav } from "../yads/components/Nav/MobileNav";
import { NavItem } from "../yads/components/Nav/NavItem";
import { SideNav } from "../yads/components/Nav/SideNav";
import { TopBar } from "../yads/components/TopBar";
import { Link } from "../yads/components/Link";
import { Toast } from "../yads/components/Toast";
import { focusRing } from "../yads/lib/focus";
import { Overview, ProjectLinks } from "./Overview";
import { Services } from "./Services";
import { Activity, useActivityPreview } from "./Activity";
import { ManagerUpdate, useUpdates } from "./UpdateNotice";
import { ProfilePicker, Profiles } from "./Profiles";
import { readTheme, saveTheme } from "./theme";

// Traffic and Settings load on first use, which keeps the first download
// small on a phone or a slow tunnel.
const Traffic = lazy(() =>
  import("./Traffic").then((module) => ({ default: module.Traffic })),
);
const Settings = lazy(() =>
  import("./Settings").then((module) => ({ default: module.Settings })),
);

// LazyPage shows a placeholder while a page's code loads, and a way out if
// it could not be loaded, without taking down the rest of the dashboard.
class LazyPage extends Component<
  { children: ReactNode; label: string },
  { failed: boolean }
> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (this.state.failed)
      return (
        <Banner
          type="danger"
          title={"Couldn’t load " + this.props.label}
          action={
            <Button appearance="secondary" onClick={() => location.reload()}>
              Reload page
            </Button>
          }
        >
          The dashboard may have been updated. Reloading the page fetches the
          current version.
        </Banner>
      );
    return (
      <Suspense
        fallback={<LoadingPanel label={"Loading " + this.props.label + "…"} />}
      >
        {this.props.children}
      </Suspense>
    );
  }
}

export function App() {
  const [session, setSession] = useState<Session>();
  const [error, setError] = useState("");
  useEffect(() => {
    client()
      .session()
      .then(setSession)
      .catch((e) => setError(errorText(e)));
  }, []);
  const expire = useCallback(
    () =>
      setSession((s) =>
        s ? { ...s, authenticated: false, csrfToken: undefined } : s,
      ),
    [],
  );
  const api = useMemo(
    () => client(session?.csrfToken, expire),
    [session?.csrfToken, expire],
  );
  const scoped = useCallback(
    (id: string) => client(session?.csrfToken, expire, id),
    [session?.csrfToken, expire],
  );
  if (error)
    return (
      <main className="gate">
        <Banner
          type="danger"
          title="Couldn’t connect to the dashboard"
          action={<Button onClick={() => location.reload()}>Retry</Button>}
        >
          {error}
        </Banner>
      </main>
    );
  if (!session)
    return (
      <main className="gate">
        <LoadingPanel label="Connecting…" />
      </main>
    );
  if (!session.authenticated) return <SignIn done={setSession} />;
  return (
    <ProfileDashboard
      api={api}
      scoped={scoped}
      session={session}
      logout={async () => {
        // Sign out in the browser only once the server has ended the
        // session; a 401 here means it already had, and expires it too.
        await api.logout();
        expire();
      }}
    />
  );
}

export function SignIn({ done }: { done: (s: Session) => void }) {
  return (
    <main className="gate">
      <div className="login stack">
        <Brand />
        <Heading level={1}>Sign in</Heading>
        <Text color="subtle">
          Enter the dashboard password set in DASHBOARD_PASSWORD.
        </Text>
        <Form
          submit="Sign in"
          action={async (data) =>
            done(await client().login(String(data.get("password") ?? "")))
          }
        >
          <TextField
            name="password"
            type="password"
            label="Password"
            autoComplete="current-password"
            required
            autoFocus
          />
        </Form>
      </div>
    </main>
  );
}

const tabs = {
  Dashboard: LayoutDashboard,
  Services: Boxes,
  Traffic: ChartNoAxesCombined,
  Activity: ActivityIcon,
  Settings: SettingsIcon,
};
export type Page = keyof typeof tabs;
type Modal = {
  id: number;
  title: string;
  content: ReactNode;
  description?: ReactNode;
  // What the tunnel looked like when the dialog opened, so the dialog can
  // say when polling has seen a change since.
  opened?: string;
};

// stateKey sums up the parts of the state a dialog is built from. Poll
// times are left out, so it only changes when the tunnel itself does.
function stateKey(s?: State) {
  if (!s) return "";
  return JSON.stringify([
    s.status.paused,
    s.status.hosts,
    s.rules,
    s.overrides,
    s.settings,
    s.history?.[0]?.id ?? "",
  ]);
}

type Notice = { title: string; description?: string; failed?: boolean };

export type Ui = {
  api: Api;
  state: State;
  updates?: Updates;
  dashboardIssue?: string;
  dismissDashboardIssue?: () => void;
  refresh: () => Promise<void>;
  show: (title: string, content: ReactNode) => void;
  showScoped: (title: string, render: (close: () => void) => ReactNode) => void;
  confirm: (
    title: string,
    description: ReactNode,
    render: (
      close: () => void,
      cancelRef: React.Ref<HTMLButtonElement>,
    ) => ReactNode,
  ) => void;
  close: () => void;
  readOnly?: boolean;
  managedProfile?: boolean;
};

export const POLL_INTERVAL = 5000;
const REQUEST_LIMIT = 15000;
const timedOut = new Error("timed out");

function initialPage(): Page {
  const name =
    location.hash.slice(1) ||
    new URLSearchParams(location.search).get("view") ||
    "";
  return Object.hasOwn(tabs, name) ? (name as Page) : "Dashboard";
}

function ProfileDashboard({
  api,
  scoped,
  session,
  logout,
}: {
  api: Api;
  scoped: (id: string) => Api;
  session: Session;
  logout: () => Promise<void>;
}) {
  const [catalogue, setCatalogue] = useState<TunnelProfiles>();
  const [preferred, setPreferred] = useState("default");
  const [error, setError] = useState("");
  const reload = useCallback(
    async (select?: string, signal?: AbortSignal) => {
      setError("");
      try {
        const list = await api.profiles(signal);
        if (signal?.aborted) return;
        setCatalogue(list);
        if (select) setPreferred(select);
      } catch (e) {
        if (signal?.aborted) return;
        // Keep the list already shown; the error is a banner over it, and
        // only replaces the page when there is no list yet.
        setError(errorText(e));
      }
    },
    [api],
  );

  useEffect(() => {
    const request = new AbortController();
    void reload(undefined, request.signal);
    return () => request.abort();
  }, [reload]);

  const profile =
    catalogue?.profiles.find((p) => p.id === preferred) ??
    catalogue?.profiles[0];
  const id = profile?.id;
  const scopedApi = useMemo(() => (id ? scoped(id) : api), [api, id, scoped]);

  if (!catalogue) {
    return (
      <main className="gate">
        {error ? (
          <Banner
            type="danger"
            title="Couldn’t load tunnel profiles"
            action={
              <Button appearance="secondary" onClick={() => void reload()}>
                Retry loading tunnels
              </Button>
            }
          >
            {error}
          </Banner>
        ) : (
          <LoadingPanel label="Loading tunnel profiles…" />
        )}
      </main>
    );
  }

  return (
    <Toast.Provider>
      <Dashboard
        key={profile ? profile.id + ":" + String(profile.active) : "no-profile"}
        api={scopedApi}
        session={session}
        logout={logout}
        profileId={profile?.id}
        canWrite={profile?.active === true}
        profiles={catalogue}
        profilesError={error}
        dismissProfilesError={() => setError("")}
        reloadProfiles={reload}
        onSelectProfile={setPreferred}
        managementApi={api}
      />
      <Toast.Viewport />
    </Toast.Provider>
  );
}

function Dashboard({
  api,
  session,
  logout,
  profileId,
  canWrite,
  profiles,
  profilesError,
  dismissProfilesError,
  reloadProfiles,
  onSelectProfile,
  managementApi,
}: {
  api: Api;
  session: Session;
  logout: () => Promise<void>;
  profileId?: string;
  canWrite: boolean;
  profiles?: TunnelProfiles;
  profilesError?: string;
  dismissProfilesError?: () => void;
  reloadProfiles: (select?: string) => Promise<void>;
  onSelectProfile: (select: string) => void;
  managementApi: Api;
}) {
  const [state, setState] = useState<State>();
  const updates = useUpdates(api);
  const [page, setPage] = useState<Page>(initialPage);
  const isTraffic = page === "Traffic";
  const preview = useActivityPreview(api, page === "Activity");
  const content = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    if (content.current) content.current.scrollTop = 0;
  }, [page]);
  const [collapsed, setCollapsed] = useState(false);
  const [modal, setModal] = useState<Modal>();
  const modalId = useRef(0);
  const [error, setError] = useState("");
  const toast = Toast.useToast();
  const cancelRef = useRef<HTMLButtonElement>(null);
  const [busy, setBusy] = useState(false);
  const [dark, setDark] = useState(() => readTheme() === "dark");
  const inflight = useRef<AbortController | undefined>(undefined);

  useEffect(() => {
    const navigate = () => setPage(initialPage());
    window.addEventListener("hashchange", navigate);
    window.addEventListener("popstate", navigate);
    return () => {
      window.removeEventListener("hashchange", navigate);
      window.removeEventListener("popstate", navigate);
    };
  }, []);
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    saveTheme(dark ? "dark" : "light");
  }, [dark]);

  // Each refresh cancels the one before it, so an old answer that arrives
  // late never replaces a newer one, and gives up after a while so a hung
  // request can't stop the dashboard from updating.
  const refresh = useCallback(async () => {
    inflight.current?.abort();
    const request = new AbortController();
    inflight.current = request;
    const limit = setTimeout(() => request.abort(timedOut), REQUEST_LIMIT);
    try {
      const s = await api.state(request.signal);
      if (request.signal.aborted) return;
      setState(s);
      setError("");
    } catch (e) {
      if (request.signal.reason === timedOut)
        setError("The service did not answer in time. Trying again.");
      else if (!request.signal.aborted) setError(errorText(e));
    } finally {
      clearTimeout(limit);
      if (inflight.current === request) inflight.current = undefined;
    }
  }, [api]);

  // Poll again a few seconds after the last answer, never on a fixed beat,
  // so a slow service is never sent a second request while one is waiting.
  useEffect(() => {
    // Polling goes on behind a dialog: the dialog's content was built when
    // it opened and is not redrawn, and it says when the tunnel changed.
    if (!profileId || isTraffic) return;
    const stop = startPolling(refresh, POLL_INTERVAL);
    return () => {
      stop();
      inflight.current?.abort();
    };
  }, [refresh, profileId, isTraffic]);

  const close = () => setModal(undefined);
  const closeModal = (id: number) =>
    setModal((current) => (current?.id === id ? undefined : current));
  const showScoped: Ui["showScoped"] = (title, render) => {
    const id = ++modalId.current;
    setModal({
      id,
      title,
      content: render(() => closeModal(id)),
      opened: stateKey(state),
    });
  };
  const ui: Ui | undefined = state && {
    api,
    state,
    updates,
    dashboardIssue: error || undefined,
    dismissDashboardIssue: () => setError(""),
    refresh,
    show: (title, content) => showScoped(title, () => content),
    showScoped,
    confirm: (title, description, render) => {
      const id = ++modalId.current;
      setModal({
        id,
        title,
        description,
        content: render(() => closeModal(id), cancelRef),
        opened: stateKey(state),
      });
    },
    close,
    readOnly: !canWrite,
    managedProfile: !!profileId && profileId !== "default",
  };
  const paused = state?.status.paused ?? false;
  const changedNote = modal?.opened !== undefined &&
    state &&
    stateKey(state) !== modal.opened && (
      <Text color="subtle" role="status">
        The tunnel changed since you opened this. Close it and open it again to
        work from the latest state.
      </Text>
    );

  async function act(action: () => Promise<string | Notice>) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      const answer = await action();
      const notice = typeof answer === "string" ? { title: answer } : answer;
      toast.add({
        type: notice.failed ? "danger" : "success",
        title: notice.title,
        description: notice.description,
      });
      await refresh();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  }

  async function signOut() {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await logout(); // on success this page goes away
    } catch (e) {
      setError(
        "You are still signed in. " + errorText(e) + " Try signing out again.",
      );
      setBusy(false);
    }
  }

  const project = (
    <>
      <Text color="subtle" size="sm" className="px-2">
        Version {session.version}
      </Text>
      <ProjectLinks />
    </>
  );
  const navItems = (iconOnly: boolean) => (
    <SideNav.Section header="Workspace">
      {(Object.keys(tabs) as Page[]).map((name) => {
        const href = "?view=" + name + "#" + name;
        return (
          <NavItem
            key={name}
            href={href}
            selected={page === name}
            startIcon={iconOnly ? tabs[name] : undefined}
            onClick={(event) => {
              if (
                event.button !== 0 ||
                event.altKey ||
                event.ctrlKey ||
                event.metaKey ||
                event.shiftKey
              )
                return;
              event.preventDefault();
              if (page !== name || location.hash !== "#" + name) {
                window.history.pushState(null, "", href);
                setPage(name);
              }
            }}
          >
            {name}
          </NavItem>
        );
      })}
    </SideNav.Section>
  );
  const modeLabel = dark ? "Switch to light mode" : "Switch to dark mode";
  const logo = (
    <img
      className="size-full object-contain"
      src="/favicon.svg"
      alt="Pangolin Tunnel"
      width="40"
      height="40"
    />
  );

  return (
    <>
      <AppShell>
        <a
          href={"#" + page}
          className={["dashboard-skip", ...focusRing].join(" ")}
          onClick={(event) => {
            event.preventDefault();
            content.current?.focus();
          }}
        >
          Skip to content
        </a>
        <SideNav
          aria-label="Dashboard"
          collapsed={collapsed}
          onCollapsedChange={setCollapsed}
          logo={logo}
          top={
            collapsed ? undefined : (
              <Text size="sm" className="px-2">
                Pangolin Tunnel
              </Text>
            )
          }
          bottom={collapsed ? undefined : project}
        >
          {navItems(collapsed)}
        </SideNav>
        <AppShell.Page>
          <TopBar
            className="max-sm:flex-wrap max-sm:[&>div]:basis-full max-sm:[&>div]:justify-start"
            start={
              <div className="line">
                <Heading level={1}>{page}</Heading>
                {!isTraffic && profiles && profileId && !canWrite && (
                  <StatusBadge tone="wait">Inactive profile</StatusBadge>
                )}
                {!isTraffic && paused && canWrite && (
                  <StatusBadge tone="wait">Syncing paused</StatusBadge>
                )}
              </div>
            }
            end={
              <div className="line tools">
                {!isTraffic && (
                  <>
                    {profiles &&
                      profileId &&
                      (profiles.enabled || profiles.profiles.length > 1) && (
                        <ProfilePicker
                          profiles={profiles.profiles}
                          selected={profileId}
                          disabled={busy || !!modal}
                          onSelect={onSelectProfile}
                        />
                      )}
                    <Button
                      appearance="ghost"
                      aria-label="Refresh"
                      startIcon={RefreshCw}
                      onClick={() =>
                        void (profileId
                          ? Promise.all([refresh(), reloadProfiles()])
                          : reloadProfiles())
                      }
                    />
                    <Button
                      appearance="secondary"
                      disabled={busy || !state || !canWrite}
                      onClick={() =>
                        act(async () => {
                          await api.pause(!paused);
                          return paused
                            ? "Syncing resumed."
                            : "Syncing paused. Cloudflare stays as it is until you resume.";
                        })
                      }
                    >
                      {paused ? "Resume" : "Pause"}
                    </Button>
                    <Button
                      disabled={busy || paused || !state || !canWrite}
                      onClick={() =>
                        act(async () => {
                          const run = await api.sync();
                          return syncNotice(run.result);
                        })
                      }
                    >
                      {busy ? "Syncing…" : "Sync now"}
                    </Button>
                  </>
                )}
                <Button
                  appearance="ghost"
                  aria-label={modeLabel}
                  startIcon={dark ? Sun : Moon}
                  onClick={() => setDark(!dark)}
                />
                {session.authMode === "password" && (
                  <Button
                    appearance="ghost"
                    aria-label="Sign out"
                    startIcon={LogOut}
                    disabled={busy}
                    onClick={() => void signOut()}
                  />
                )}
              </div>
            }
          />
          <AppShell.Content
            ref={content}
            id={page}
            tabIndex={0}
            className={focusRing.join(" ")}
          >
            {profilesError && (
              <Banner
                type="danger"
                title="Couldn’t refresh the tunnel profiles"
                onDismiss={dismissProfilesError}
                dismissLabel="Dismiss profile list error"
              >
                {profilesError}
              </Banner>
            )}
            {error && (page !== "Dashboard" || !ui) && (
              <Banner
                type="danger"
                title="Couldn’t complete the dashboard request"
                onDismiss={() => setError("")}
              >
                {error}
              </Banner>
            )}
            <KeepMounted mode={isTraffic ? "visible" : "hidden"}>
              <div
                className={
                  isTraffic
                    ? "route-enter motion-reduce:animate-none"
                    : undefined
                }
              >
                <LazyPage label="Traffic">
                  <Traffic api={managementApi} showError={!error} />
                </LazyPage>
              </div>
            </KeepMounted>
            {!isTraffic && (
              <div
                key={page}
                className="stack route-enter motion-reduce:animate-none"
              >
                {page === "Settings" && profiles && (
                  <Profiles
                    catalogue={profiles}
                    api={managementApi}
                    refresh={reloadProfiles}
                    show={showScoped}
                  />
                )}
                {profileId &&
                  !canWrite &&
                  page !== "Settings" &&
                  (page !== "Dashboard" || !ui) &&
                  !error && (
                    <Text color="subtle">
                      This profile is inactive. Preview changes in Activity,
                      then activate it in Settings.
                    </Text>
                  )}
                {!profileId && profiles && page !== "Settings" && !error && (
                  <Banner
                    type="info"
                    title="No tunnel profiles"
                    action={<Link href="#Settings">Open tunnel settings</Link>}
                  >
                    Add a tunnel profile before managing hostnames.
                  </Banner>
                )}
                {ui ? (
                  <Page page={page} ui={ui} previewTrigger={preview.trigger} />
                ) : (
                  !error &&
                  (!profiles || !!profileId) && <PageSkeleton page={page} />
                )}
              </div>
            )}
            <ManagerUpdate release={updates?.manager} />
          </AppShell.Content>
        </AppShell.Page>
        {preview.panel}
        <MobileNav aria-label="Dashboard" logo={logo}>
          {navItems(false)}
          <SideNav.Section header="Project">{project}</SideNav.Section>
        </MobileNav>
      </AppShell>
      {modal &&
        (modal.description ? (
          <AlertDialog
            key={modal.id}
            open
            onOpenChange={(open) => {
              if (!open) closeModal(modal.id);
            }}
          >
            <AlertDialog.Popup initialFocus={cancelRef}>
              <AlertDialog.Title>{modal.title}</AlertDialog.Title>
              <AlertDialog.Body>
                <AlertDialog.Description>
                  {modal.description}
                </AlertDialog.Description>
                {changedNote}
                {modal.content}
              </AlertDialog.Body>
            </AlertDialog.Popup>
          </AlertDialog>
        ) : (
          <Dialog
            key={modal.id}
            open
            disablePointerDismissal
            onOpenChange={(open) => {
              if (!open) closeModal(modal.id);
            }}
          >
            <Dialog.Popup>
              <div className="bar">
                <Dialog.Title>{modal.title}</Dialog.Title>
                <Dialog.Close />
              </div>
              <Dialog.Body>
                {changedNote}
                {modal.content}
              </Dialog.Body>
            </Dialog.Popup>
          </Dialog>
        ))}
    </>
  );
}

// syncNotice says what a sync from the header came to. A run held by the
// removal limit is the safety check working, not an error.
function syncNotice(result: string): Notice {
  switch (result) {
    case "unchanged":
      return { title: "Everything is already in sync." };
    case "success":
      return { title: "Sync finished." };
    case "dry-run":
      return {
        title: "Dry run finished. Nothing was changed. See Activity.",
      };
    case "held":
      return { title: "Removals held for review. See Activity." };
    default:
      return {
        title: "Sync needs attention",
        description: "Sync finished with errors. See Activity.",
        failed: true,
      };
  }
}

function Page({
  page,
  ui,
  previewTrigger,
}: {
  page: Page;
  ui: Ui;
  previewTrigger: ReactNode;
}) {
  switch (page) {
    case "Services":
      return <Services ui={ui} />;
    case "Activity":
      return <Activity ui={ui} previewTrigger={previewTrigger} />;
    case "Settings":
      return (
        <LazyPage label="Settings">
          <Settings ui={ui} />
        </LazyPage>
      );
    default:
      return <Overview ui={ui} />;
  }
}
