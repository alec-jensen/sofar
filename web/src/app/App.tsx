import { useCallback, useEffect, useRef, useState } from "react";
import { ArrowDownLeft, Calculator, CloudOff, Home as HomeIcon, Inbox, Landmark, Repeat2, Settings2, ShoppingBag, Sprout } from "lucide-react";
import "../design/styles.css";
import "../design/minimal.css";
import "../design/dashboard-refresh.css";
import "../design/buy.css";
import "../design/design-match.css";
import "../design/features.css";
import "./app.css";
import { api, type AuthStatus } from "../shell/api";
import { AuthForm } from "../shell/Auth";
import { startSync } from "../data/sync";
import { useResource } from "../data/useResource";
import { applyLocale, applyTheme } from "./theme";
import { checkPin, getLock, LOCK_AFTER_MS } from "./lock";
import { navigate, takeShare, useRoute, type Screen } from "./router";
import { PrivacyProvider, ToastProvider } from "./ui";
import { useDesignEffects } from "./prefs";
import { playPageEntrance } from "../motion";
import Tools from "../screens/Tools";
import Home from "../screens/Home";
import Review from "../screens/Review";
import { Cover, MoneyScreen, Uncategorized } from "../screens/Money";
import Owed from "../screens/Owed";
import { Accounts, Activity, Bills, Rules } from "../screens/Lists";
import Settings from "../screens/Settings";
import { Buy, Insights, Onboarding, isOnboarded } from "../screens/Other";
import Add from "../screens/Add";
import Search from "../screens/Search";
import Palette from "./Palette";
import Grove from "../play/Grove";
import Access from "../screens/Access";
import Data from "../screens/Data";
import { Debts, NetWorth, Targets, Tax, Trips } from "../screens/Planning";
import Subs from "../screens/Subs";
import Recap from "../screens/Recap";
import Alerts from "../screens/Alerts";
import Reports from "../screens/Reports";
import Receipts from "../screens/Receipts";
import Import from "../screens/Import";
import Orders from "../screens/Orders";
import Holdings from "../screens/Holdings";
import Dashboard from "../screens/Dashboard";
import { StepUpProvider } from "./stepup";

type NavItem = { screen: Screen; label: string; icon: typeof HomeIcon };
// The same navigation the app always had. Screens with no slot of their own live under tools.
const SIDE: NavItem[] = [
  { screen: "home", label: "home", icon: HomeIcon },
  { screen: "review", label: "review", icon: Inbox },
  { screen: "activity", label: "history", icon: ArrowDownLeft },
  { screen: "accounts", label: "accounts", icon: Landmark },
  { screen: "money", label: "goals", icon: Sprout },
  { screen: "tools", label: "tools", icon: Calculator },
];
const SIDE_MORE: NavItem[] = [
  { screen: "subs", label: "subscriptions", icon: Repeat2 },
  { screen: "buy", label: "should i buy this", icon: ShoppingBag },
];
const TABS: NavItem[] = [SIDE[0], SIDE[1], SIDE[2], SIDE[5]];
const UNDER_HOME: Screen[] = ["accounts", "money", "subs", "bills", "owed", "uncategorized", "cover"];
const tabFor = (s: Screen): Screen => (["home", "review", "activity", "tools"].includes(s) ? s : UNDER_HOME.includes(s) ? "home" : "tools");
const ENTRANCE: Partial<Record<Screen, string>> = { home: "Overview", review: "Review inbox", activity: "Transactions", tools: "Calculators", buy: "Should I buy this" };
const PAGE_CLASS: Partial<Record<Screen, string>> = { home: "overview", review: "review-inbox", buy: "should-i-buy-this" };

export function Mark() {
  return (
    <span className="brand-mark" aria-hidden="true">
      <span />
      <span />
      <span />
    </span>
  );
}

function Brand({ onClick }: { onClick?: () => void }) {
  return (
    <a
      className="brand"
      href="#/home"
      onClick={(e) => {
        e.preventDefault();
        onClick?.();
      }}
    >
      <Mark />
      <span>
        sofar<span className="brand-dot">.</span>
      </span>
    </a>
  );
}

function AuthBrand() {
  return (
    <div className="auth-brand">
      <Mark />
      <b>sofar</b>
    </div>
  );
}

function LockScreen({ onUnlock }: { onUnlock: () => void }) {
  const [pin, setPin] = useState("");
  const [bad, setBad] = useState(false);
  return (
    <div className="auth-shell" role="dialog" aria-modal="true" aria-label="locked">
      <AuthBrand />
      <form
        className="card auth-card"
        onSubmit={async (e) => {
          e.preventDefault();
          if (await checkPin(pin)) onUnlock();
          else {
            setBad(true);
            setPin("");
          }
        }}
      >
        <h1>sofar is locked</h1>
        <label className="field">
          pin
          <input type="password" inputMode="numeric" autoFocus value={pin} onChange={(e) => setPin(e.target.value.replace(/\D/g, ""))} />
        </label>
        {bad && (
          <p className="error" role="alert">
            that is not the pin.
          </p>
        )}
        <button className="button primary full">unlock</button>
      </form>
    </div>
  );
}

function Signed({ status, onChanged }: { status: AuthStatus; onChanged: () => void }) {
  const { screen, param } = useRoute();
  const count = useResource<{ review_count: number }>("/sync/changes");
  const conns = useResource<{ items: unknown[] }>("/connections");
  const started = useRef(false);
  const [locked, setLocked] = useState(() => getLock().enabled);
  const [shared] = useState(() => takeShare());
  const [offline, setOffline] = useState(() => !navigator.onLine);
  const [compact, setCompact] = useState(() => window.innerWidth <= 700);

  useEffect(() => startSync(), []);
  useEffect(() => {
    const n = count.data?.review_count ?? 0;
    const nav = navigator as Navigator & { setAppBadge?: (n?: number) => Promise<void>; clearAppBadge?: () => Promise<void> };
    if (n > 0) nav.setAppBadge?.(n).catch(() => {});
    else nav.clearAppBadge?.().catch(() => {});
  }, [count.data?.review_count]);
  useEffect(() => {
    let away = 0;
    const on = () => {
      if (document.visibilityState === "hidden") away = Date.now();
      else if (getLock().enabled && away && Date.now() - away > LOCK_AFTER_MS) setLocked(true);
    };
    document.addEventListener("visibilitychange", on);
    return () => document.removeEventListener("visibilitychange", on);
  }, []);
  useEffect(() => {
    const on = () => setOffline(false);
    const off = () => setOffline(true);
    window.addEventListener("online", on);
    window.addEventListener("offline", off);
    return () => {
      window.removeEventListener("online", on);
      window.removeEventListener("offline", off);
    };
  }, []);
  useEffect(() => {
    const query = window.matchMedia("(max-width: 700px)");
    const update = () => setCompact(query.matches);
    query.addEventListener("change", update);
    return () => query.removeEventListener("change", update);
  }, []);
  // a new screen opens at the top and settles in with the same staggered entrance the app always had
  useEffect(() => {
    window.scrollTo(0, 0);
    const frame = requestAnimationFrame(() => playPageEntrance(ENTRANCE[screen] ?? screen));
    return () => cancelAnimationFrame(frame);
  }, [screen]);

  if (locked) return <LockScreen onUnlock={() => setLocked(false)} />;
  // a browser that has never been through setup, with nothing connected yet, starts there (the old first-run flow)
  if (!isOnboarded() && screen === "home" && conns.data !== undefined && conns.data.items.length === 0) started.current = true;
  if (screen === "onboarding" || (started.current && !isOnboarded())) return <Onboarding />;

  const body = {
    home: <Home />,
    review: <Review />,
    uncategorized: <Uncategorized />,
    cover: <Cover />,
    owed: <Owed />,
    money: <MoneyScreen />,
    bills: <Bills />,
    accounts: <Accounts />,
    rules: <Rules />,
    activity: <Activity />,
    insights: <Insights />,
    settings: <Settings status={status} onChanged={onChanged} />,
    onboarding: <Onboarding />,
    buy: <Buy />,
    add: <Add shared={shared?.text} />,
    grove: <Grove />,
    access: <Access />,
    data: <Data />,
    networth: <NetWorth />,
    subs: <Subs />,
    recap: <Recap />,
    alerts: <Alerts />,
    reports: <Reports />,
    receipts: <Receipts />,
    import: <Import />,
    orders: <Orders />,
    holdings: <Holdings />,
    dashboard: <Dashboard />,
    debts: <Debts />,
    trips: <Trips />,
    tax: <Tax />,
    targets: <Targets />,
    tools: <Tools />,
    search: <Search key={param} initial={decodeURIComponent(param)} />,
  }[screen];
  const review = count.data?.review_count ?? 0;
  const mobileActive = tabFor(screen);
  const pageClass = PAGE_CLASS[screen] ?? screen;
  const nav = (n: NavItem) => (
    <button key={n.screen} className={`nav-item ${screen === n.screen ? "active" : ""}`} aria-current={screen === n.screen ? "page" : undefined} onClick={() => navigate(n.screen)}>
      <n.icon size={19} aria-hidden="true" />
      {n.label}
      {n.screen === "review" && review > 0 && <span className="nav-count">{review > 99 ? "99+" : review}</span>}
    </button>
  );
  return (
    <div className={`app-shell page-${pageClass}`}>
      <aside className="sidebar" inert={compact}>
        <Brand onClick={() => navigate("home")} />
        <nav aria-label="main">
          {SIDE.map(nav)}
          <div className="nav-divider" />
          {SIDE_MORE.map(nav)}
        </nav>
        <div className="sidebar-bottom">
          <button className={`nav-item ${screen === "settings" ? "active" : ""}`} aria-current={screen === "settings" ? "page" : undefined} onClick={() => navigate("settings")}>
            <Settings2 size={19} aria-hidden="true" />
            settings
          </button>
        </div>
      </aside>
      <div className="main-shell">
        {offline && (
          <div className="offline-banner" role="status">
            <CloudOff size={16} aria-hidden="true" />
            you are offline. your saved data is here, and changes will sync when you reconnect.
          </div>
        )}
        <main>{body}</main>
        <Palette />
        <nav className="mobile-tabbar" aria-label="main navigation">
          {TABS.map((t) => (
            <button key={t.screen} className={mobileActive === t.screen ? "active" : ""} aria-current={mobileActive === t.screen ? "page" : undefined} onClick={() => navigate(t.screen)}>
              <t.icon size={18} aria-hidden="true" />
              <span>{t.label}</span>
              {t.screen === "review" && review > 0 && (
                <span className="tab-count" aria-label={`${review} to review`}>
                  {review > 99 ? "99+" : review}
                </span>
              )}
            </button>
          ))}
        </nav>
      </div>
    </div>
  );
}

export default function App() {
  const [status, setStatus] = useState<AuthStatus | null>(null);
  const [failed, setFailed] = useState(false);
  useDesignEffects();
  const refresh = useCallback(async () => {
    try {
      setStatus(await api<AuthStatus>("/auth/status"));
      setFailed(false);
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => {
    applyTheme();
    applyLocale();
    void refresh();
  }, [refresh]);

  let inner;
  if (failed && !status)
    inner = (
      <div className="auth-shell">
        <AuthBrand />
        <div className="card auth-card">
          <p>can not reach sofar right now.</p>
          <button className="button" onClick={refresh}>
            try again
          </button>
        </div>
      </div>
    );
  else if (!status)
    inner = (
      <div className="loading" aria-busy="true">
        <Mark />
        <p>getting your bearings…</p>
      </div>
    );
  else if (!status.authenticated)
    inner = (
      <div className="auth-shell">
        <AuthBrand />
        <AuthForm setup={status.setup} onComplete={refresh} />
      </div>
    );
  else inner = <Signed status={status} onChanged={refresh} />;
  return (
    <PrivacyProvider>
      <ToastProvider>
        <StepUpProvider>{inner}</StepUpProvider>
      </ToastProvider>
    </PrivacyProvider>
  );
}
