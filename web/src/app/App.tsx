import { useCallback, useEffect, useState } from "react";
import { Home as HomeIcon, Inbox, Wallet, Users, Menu } from "lucide-react";
import "./app.css";
import { api, type AuthStatus } from "../shell/api";
import { AuthForm } from "../shell/Auth";
import { startSync } from "../data/sync";
import { useResource } from "../data/useResource";
import { applyLocale, applyTheme } from "./theme";
import { checkPin, getLock, LOCK_AFTER_MS } from "./lock";
import { navigate, takeShare, useRoute, type Screen } from "./router";
import { PrivacyProvider, ToastProvider } from "./ui";
import Home from "../screens/Home";
import Review from "../screens/Review";
import { Cover, MoneyScreen, Uncategorized } from "../screens/Money";
import Owed from "../screens/Owed";
import { Accounts, Activity, Bills, Rules } from "../screens/Lists";
import Settings from "../screens/Settings";
import { Buy, Insights, Onboarding } from "../screens/Other";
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

const TABS: { screen: Screen; label: string; icon: typeof HomeIcon }[] = [
  { screen: "home", label: "home", icon: HomeIcon },
  { screen: "review", label: "review", icon: Inbox },
  { screen: "money", label: "money", icon: Wallet },
  { screen: "owed", label: "owed", icon: Users },
];
const MORE: { screen: Screen; label: string }[] = [
  { screen: "search", label: "search and bulk edit" },
  { screen: "grove", label: "grove" },
  { screen: "add", label: "add a transaction" },
  { screen: "uncategorized", label: "uncategorized" },
  { screen: "cover", label: "cover an overspend" },
  { screen: "bills", label: "bills and subscriptions" },
  { screen: "accounts", label: "accounts and data health" },
  { screen: "rules", label: "rules and learning" },
  { screen: "activity", label: "activity" },
  { screen: "insights", label: "insights" },
  { screen: "buy", label: "should i buy this?" },
  { screen: "onboarding", label: "set up again" },
  { screen: "alerts", label: "alerts" },
  { screen: "recap", label: "how the month went" },
  { screen: "reports", label: "reports" },
  { screen: "subs", label: "subscriptions" },
  { screen: "receipts", label: "receipts" },
  { screen: "import", label: "import a file" },
  { screen: "orders", label: "order history" },
  { screen: "holdings", label: "investments" },
  { screen: "dashboard", label: "home layout" },
  { screen: "networth", label: "net worth" },
  { screen: "debts", label: "debts" },
  { screen: "trips", label: "trips" },
  { screen: "tax", label: "tax" },
  { screen: "targets", label: "soft targets" },
  { screen: "data", label: "your data: export, backup, delete" },
  { screen: "access", label: "access and security" },
  { screen: "settings", label: "settings" },
];

function Mark() {
  return (
    <span className="mark" aria-hidden="true">
      s
    </span>
  );
}

function More() {
  return (
    <section className="page" aria-label="more">
      <h1>more</h1>
      <ul className="list">
        {MORE.map((m) => (
          <li key={m.screen}>
            <button className="button" style={{ inlineSize: "100%", textAlign: "start" }} onClick={() => navigate(m.screen)}>
              {m.label}
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

function LockScreen({ onUnlock }: { onUnlock: () => void }) {
  const [pin, setPin] = useState("");
  const [bad, setBad] = useState(false);
  return (
    <div className="auth-shell" role="dialog" aria-modal="true" aria-label="locked">
      <div className="brand">
        <Mark />
        <b>sofar is locked</b>
      </div>
      <form
        className="stack"
        onSubmit={async (e) => {
          e.preventDefault();
          if (await checkPin(pin)) onUnlock();
          else {
            setBad(true);
            setPin("");
          }
        }}
      >
        <label className="field">
          pin
          <input type="password" inputMode="numeric" autoFocus value={pin} onChange={(e) => setPin(e.target.value.replace(/\D/g, ""))} />
        </label>
        {bad && (
          <p className="state state-error" role="alert">
            that is not the pin.
          </p>
        )}
        <button className="button button-primary">unlock</button>
      </form>
    </div>
  );
}

function Signed({ status, onChanged }: { status: AuthStatus; onChanged: () => void }) {
  const { screen, param } = useRoute();
  const [more, setMore] = useState(false);
  const count = useResource<{ review_count: number }>("/sync/changes");
  const [locked, setLocked] = useState(() => getLock().enabled);
  const [shared] = useState(() => takeShare());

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
  useEffect(() => setMore(false), [screen]);

  if (locked) return <LockScreen onUnlock={() => setLocked(false)} />;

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
    search: <Search key={param} initial={decodeURIComponent(param)} />,
  }[screen];
  const review = count.data?.review_count ?? 0;
  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <Mark />
          <b>sofar</b>
        </div>
      </header>
      <main className="main">{more ? <More /> : body}</main>
      <Palette />
      <nav className="tabbar" aria-label="main">
        {TABS.map((t) => (
          <button key={t.screen} className="tab" aria-current={screen === t.screen && !more ? "page" : undefined} onClick={() => (setMore(false), navigate(t.screen))}>
            <t.icon size={20} aria-hidden="true" />
            {t.label}
            {t.screen === "review" && review > 0 && (
              <span className="badge" aria-label={`${review} to review`}>
                {review > 99 ? "99+" : review}
              </span>
            )}
          </button>
        ))}
        <button className="tab" aria-current={more ? "page" : undefined} onClick={() => setMore((v) => !v)}>
          <Menu size={20} aria-hidden="true" />
          more
        </button>
      </nav>
    </div>
  );
}

export default function App() {
  const [status, setStatus] = useState<AuthStatus | null>(null);
  const [failed, setFailed] = useState(false);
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
        <div className="brand">
          <Mark />
          <b>sofar</b>
        </div>
        <p>can not reach sofar right now.</p>
        <button className="button" onClick={refresh}>
          try again
        </button>
      </div>
    );
  else if (!status)
    inner = (
      <div className="auth-shell" aria-busy="true">
        <div className="brand">
          <Mark />
          <b>sofar</b>
        </div>
        <p>getting your bearings…</p>
      </div>
    );
  else if (!status.authenticated)
    inner = (
      <div className="auth-shell">
        <div className="brand">
          <Mark />
          <b>sofar</b>
        </div>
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
