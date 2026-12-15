import {
  useCallback,
  useEffect,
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
  PanelLeft,
  Pause,
  Play,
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
  Icon as Glyph,
  Heading,
  LoadingPanel,
  Text,
} from "./ui";
import { AlertDialog } from "../yads/components/AlertDialog";
import { Link } from "../yads/components/Link";
import { Toast } from "../yads/components/Toast";
import { focusRing } from "../yads/lib/focus";
import { Overview, ProjectLinks } from "./Overview";
import { Services } from "./Services";
import { Traffic } from "./Traffic";
import { Activity } from "./Activity";
import { Settings } from "./Settings";
import { ManagerUpdate, useUpdates } from "./UpdateNotice";
import { ProfilePicker, Profiles } from "./Profiles";
import { readTheme, saveTheme } from "./theme";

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
};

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
        setCatalogue(undefined);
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
  reloadProfiles: (select?: string) => Promise<void>;
  onSelectProfile: (select: string) => void;
  managementApi: Api;
}) {
  const [state, setState] = useState<State>();
  const updates = useUpdates(api);
  const [page, setPage] = useState<Page>(initialPage);
  const isTraffic = page === "Traffic";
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
    if (modal || !profileId || isTraffic) return;
    const stop = startPolling(refresh, POLL_INTERVAL);
    return () => {
      stop();
      inflight.current?.abort();
    };
  }, [refresh, modal, profileId, isTraffic]);

  const close = () => setModal(undefined);
  const closeModal = (id: number) =>
    setModal((current) => (current?.id === id ? undefined : current));
  const showScoped: Ui["showScoped"] = (title, render) => {
    const id = ++modalId.current;
    setModal({ id, title, content: render(() => closeModal(id)) });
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
      });
    },
    close,
    readOnly: !canWrite,
    managedProfile: !!profileId && profileId !== "default",
  };
  const paused = state?.status.paused ?? false;

  async function act(action: () => Promise<string>) {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      const message = await action();
      const failed = message === "Sync finished with errors. See Activity.";
      toast.add({
        type: failed ? "danger" : "success",
        title: failed ? "Sync needs attention" : message,
        description: failed ? message : undefined,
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

  return (
    <>
      <div className={collapsed ? "shell collapsed" : "shell"}>
        <a
          href={"#" + page}
          className={["dashboard-skip", ...focusRing].join(" ")}
          onClick={(event) => {
            event.preventDefault();
            document.getElementById(page)?.focus();
          }}
        >
          Skip to content
        </a>
        <aside>
          <div className="bar rail-head">
            <Brand />
            <Button
              className="rail-toggle"
              appearance="ghost"
              aria-expanded={!collapsed}
              aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
              startIcon={PanelLeft}
              onClick={() => setCollapsed(!collapsed)}
            />
          </div>
          <nav aria-label="Dashboard">
            {(Object.keys(tabs) as Page[]).map((name) => {
              const Icon = tabs[name];
              return (
                <a
                  key={name}
                  className={focusRing.join(" ")}
                  href={"?view=" + name + "#" + name}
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
                      window.history.pushState(
                        null,
                        "",
                        event.currentTarget.href,
                      );
                      setPage(name);
                    }
                  }}
                  aria-label={name}
                  title={name}
                  aria-current={page === name ? "page" : undefined}
                >
                  <Glyph icon={Icon} size="small" />
                  <span>{name}</span>
                </a>
              );
            })}
          </nav>
          <div className="rail-bottom">
            <Text color="subtle" size="sm">
              Project · {session.version}
            </Text>
            <ProjectLinks />
          </div>
          <button
            type="button"
            className={["mode", ...focusRing].join(" ")}
            aria-label={dark ? "Switch to light mode" : "Switch to dark mode"}
            onClick={() => setDark(!dark)}
          >
            <Glyph icon={dark ? Sun : Moon} size="small" />
            <span>{dark ? "Light mode" : "Dark mode"}</span>
          </button>
        </aside>
        <div className="workspace">
          <header className="bar">
            <div className="line">
              <Heading level={1}>{page}</Heading>
              {!isTraffic && profiles && profileId && !canWrite && (
                <StatusBadge tone="wait">Inactive profile</StatusBadge>
              )}
              {!isTraffic && paused && canWrite && (
                <StatusBadge tone="wait">Syncing paused</StatusBadge>
              )}
            </div>
            <div className="line tight tools">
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
                      void (profileId ? refresh() : reloadProfiles())
                    }
                  />
                  <Button
                    appearance="secondary"
                    startIcon={paused ? Play : Pause}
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
                    startIcon={RefreshCw}
                    disabled={busy || paused || !state || !canWrite}
                    onClick={() =>
                      act(async () => {
                        const run = await api.sync();
                        return run.result === "unchanged"
                          ? "Everything is already in sync."
                          : run.result === "success"
                            ? "Sync finished."
                            : run.result === "dry-run"
                              ? "Dry run finished. Nothing was changed. See Activity."
                              : "Sync finished with errors. See Activity.";
                      })
                    }
                  >
                    {busy ? "Syncing…" : "Sync now"}
                  </Button>
                </>
              )}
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
          </header>
          <main id={page} className="stack" tabIndex={-1}>
            {error && (page !== "Dashboard" || !ui) && (
              <Banner
                type="danger"
                title="Couldn’t complete the dashboard request"
                onDismiss={() => setError("")}
              >
                {error}
              </Banner>
            )}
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
              !isTraffic &&
              page !== "Settings" &&
              (page !== "Dashboard" || !ui) && (
                <Banner
                  type="info"
                  title="This profile is inactive. Preview changes in Activity, then activate it from Settings when ready."
                />
              )}
            {!profileId && profiles && !isTraffic && page !== "Settings" && (
              <Banner
                type="info"
                title="No tunnel profile is configured."
                action={<Link href="#Settings">Open tunnel settings</Link>}
              />
            )}
            {isTraffic ? (
              <Traffic api={managementApi} />
            ) : ui ? (
              <Page page={page} ui={ui} />
            ) : (
              !error && (!profiles || !!profileId) && <LoadingPanel />
            )}
            <ManagerUpdate release={updates?.manager} />
          </main>
        </div>
      </div>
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
              <Dialog.Body>{modal.content}</Dialog.Body>
            </Dialog.Popup>
          </Dialog>
        ))}
    </>
  );
}

function Page({ page, ui }: { page: Page; ui: Ui }) {
  switch (page) {
    case "Services":
      return <Services ui={ui} />;
    case "Activity":
      return <Activity ui={ui} />;
    case "Settings":
      return <Settings ui={ui} />;
    default:
      return <Overview ui={ui} />;
  }
}
