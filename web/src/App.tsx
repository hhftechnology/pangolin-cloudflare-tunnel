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
import { client, errorText, type Api, type Session, type State } from "./api";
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
        await api.logout().catch(() => undefined);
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
type Modal = { title: string; content: ReactNode };

export type Ui = {
  api: Api;
  state: State;
  refresh: () => Promise<void>;
  show: (title: string, content: ReactNode) => void;
  close: () => void;
  navigate: (page: Page) => void;
};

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
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const [dark, setDark] = useState(
    () => localStorage.getItem("theme") !== "light",
  );
  const generation = useRef(0);

  useEffect(() => {
    history.replaceState(null, "", "#" + page);
  }, [page]);
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    localStorage.setItem("theme", dark ? "dark" : "light");
  }, [dark]);

  const refresh = useCallback(async () => {
    const stamp = ++generation.current;
    try {
      const s = await api.state();
      if (stamp !== generation.current) return;
      setState(s);
      setError("");
    } catch (e) {
      if (stamp === generation.current) setError(errorText(e));
    }
  }, [api]);

  useEffect(() => {
    if (modal) return;
    void refresh();
    const timer = setInterval(() => {
      if (!document.hidden) void refresh();
    }, 5000);
    return () => {
      clearInterval(timer);
      generation.current++;
    };
  }, [refresh, modal]);

  const close = () => setModal(undefined);
  const ui: Ui | undefined = state && {
    api,
    state,
    refresh,
    show: (title, content) => setModal({ title, content }),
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
                  onClick={() => void logout()}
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
          open
          disablePointerDismissal
          onOpenChange={(open) => {
            if (!open) close();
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
