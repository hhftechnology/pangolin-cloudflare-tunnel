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
import { Activity } from "./Activity";
import { Settings } from "./Settings";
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
    <Dashboard
      api={api}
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
  Activity: ActivityIcon,
  Settings: SettingsIcon,
};
export type Page = keyof typeof tabs;
type Modal = { id: number; title: string; content: ReactNode };

export type Ui = {
  api: Api;
  state: State;
  refresh: () => Promise<void>;
  show: (title: string, content: ReactNode) => void;
  showScoped: (title: string, render: (close: () => void) => ReactNode) => void;
  close: () => void;
  navigate: (page: Page) => void;
};

export const POLL_INTERVAL = 5000;
const REQUEST_LIMIT = 15000;
const timedOut = new Error("timed out");

function initialPage(): Page {
  const hash = location.hash.slice(1);
  return Object.hasOwn(tabs, hash) ? (hash as Page) : "Dashboard";
}

function Dashboard({
  api,
  session,
  logout,
}: {
  api: Api;
  session: Session;
  logout: () => Promise<void>;
}) {
  const [state, setState] = useState<State>();
  const [page, setPage] = useState<Page>(initialPage);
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
    if (modal) return;
    const stop = startPolling(refresh, POLL_INTERVAL);
    return () => {
      stop();
      inflight.current?.abort();
    };
  }, [refresh, modal]);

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
    refresh,
    show: (title, content) => showScoped(title, () => content),
    showScoped,
    close,
    navigate: setPage,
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
              {paused && <StatusBadge tone="wait">Syncing paused</StatusBadge>}
            </div>
            <div className="line tight tools">
              <Button
                appearance="ghost"
                aria-label="Refresh"
                startIcon={RefreshCw}
                onClick={() => void refresh()}
              />
              <Button
                appearance="secondary"
                startIcon={paused ? Play : Pause}
                disabled={busy || !state}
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
                disabled={busy || paused || !state}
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
            {error && (
              <Banner
                type="danger"
                title={error}
                onDismiss={() => setError("")}
              />
            )}
            {notice && (
              <Banner
                type="success"
                title={notice}
                onDismiss={() => setNotice("")}
              />
            )}
            {ui ? (
              <Page page={page} ui={ui} />
            ) : (
              !error && <p role="status">Loading…</p>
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
