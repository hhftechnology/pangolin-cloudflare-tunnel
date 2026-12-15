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
} from "./ui";
import { Overview, ProjectLinks, Footer } from "./Overview";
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
          title={error}
          action={<Button onClick={() => location.reload()}>Retry</Button>}
        />
      </main>
    );
  if (!session)
    return (
      <main className="gate" role="status">
        Connecting…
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
        <h1>Sign in</h1>
        <p className="subtle">
          Enter the dashboard password set in DASHBOARD_PASSWORD.
        </p>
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
type Modal = { id: number; title: string; content: ReactNode };

export type Ui = {
  api: Api;
  state: State;
  updates?: Updates;
  refresh: () => Promise<void>;
  show: (title: string, content: ReactNode) => void;
  showScoped: (title: string, render: (close: () => void) => ReactNode) => void;
  close: () => void;
  navigate: (page: Page) => void;
  readOnly?: boolean;
  managedProfile?: boolean;
};

export const POLL_INTERVAL = 5000;
const REQUEST_LIMIT = 15000;
const timedOut = new Error("timed out");

function initialPage(): Page {
  const hash = location.hash.slice(1);
  return Object.hasOwn(tabs, hash) ? (hash as Page) : "Dashboard";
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
            title={error}
            action={
              <Button appearance="secondary" onClick={() => void reload()}>
                Retry loading tunnels
              </Button>
            }
          />
        ) : (
          <p role="status">Loading tunnel profiles…</p>
        )}
      </main>
    );
  }

  return (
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
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [dark, setDark] = useState(() => readTheme() === "dark");
  const inflight = useRef<AbortController | undefined>(undefined);

  useEffect(() => {
    history.replaceState(null, "", "#" + page);
  }, [page]);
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
    refresh,
    show: (title, content) => showScoped(title, () => content),
    showScoped,
    close,
    navigate: setPage,
    readOnly: !canWrite,
    managedProfile: !!profileId && profileId !== "default",
  };
  const paused = state?.status.paused ?? false;

  async function act(action: () => Promise<string>) {
    if (busy) return;
    setBusy(true);
    setNotice("");
    setError("");
    try {
      setNotice(await action());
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
    setNotice("");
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
                <button
                  key={name}
                  type="button"
                  aria-label={name}
                  title={name}
                  aria-current={page === name ? "page" : undefined}
                  onClick={() => setPage(name)}
                >
                  <Icon size={16} />
                  <span>{name}</span>
                </button>
              );
            })}
          </nav>
          <div className="rail-bottom">
            <p className="subtle">Project</p>
            <ProjectLinks sidebar />
          </div>
          <button
            type="button"
            className="mode"
            aria-label={dark ? "Switch to light mode" : "Switch to dark mode"}
            onClick={() => setDark(!dark)}
          >
            {dark ? <Sun size={16} /> : <Moon size={16} />}
            <span>{dark ? "Light mode" : "Dark mode"}</span>
          </button>
        </aside>
        <div className="workspace">
          <header className="bar">
            <div className="line">
              <h1>{page}</h1>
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
          <main className="stack">
            <ManagerUpdate release={updates?.manager} />
            {!isTraffic && error && (
              <Banner
                type="danger"
                title={error}
                onDismiss={() => setError("")}
              />
            )}
            {!isTraffic && notice && (
              <Banner
                type="success"
                title={notice}
                onDismiss={() => setNotice("")}
              />
            )}
            {page === "Settings" && profiles && (
              <Profiles
                catalogue={profiles}
                api={managementApi}
                refresh={reloadProfiles}
                show={showScoped}
              />
            )}
            {profileId && !canWrite && page !== "Settings" && !isTraffic && (
              <Banner
                type="info"
                title="This profile is inactive. Preview changes in Activity, then activate it from Settings when ready."
              />
            )}
            {!profileId && profiles && page !== "Settings" && (
              <Banner
                type="info"
                title="No tunnel profile is configured."
                action={
                  <Button
                    appearance="secondary"
                    onClick={() => setPage("Settings")}
                  >
                    Open tunnel settings
                  </Button>
                }
              />
            )}
            {isTraffic ? (
              <Traffic api={managementApi} />
            ) : ui ? (
              <Page page={page} ui={ui} />
            ) : (
              !error &&
              (!profiles || !!profileId) && <p role="status">Loading…</p>
            )}
          </main>
          <Footer version={session.version} />
        </div>
      </div>
      {modal && (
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
      )}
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
