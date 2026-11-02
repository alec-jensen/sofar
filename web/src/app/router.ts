import { useEffect, useState } from "react";

// One route per screen, on the hash so it works from a static host and the
// installed app alike. The bottom tab bar stays on phones.
export const SCREENS = ["home", "review", "uncategorized", "cover", "owed", "money", "bills", "accounts", "rules", "activity", "insights", "settings", "onboarding", "buy", "add", "search", "grove", "access", "data", "networth", "debts", "trips", "tax", "targets", "subs", "recap", "alerts", "reports", "receipts", "import", "orders", "holdings", "dashboard", "tools"] as const;
export type Screen = (typeof SCREENS)[number];

export function parse(hash: string): { screen: Screen; param: string } {
  const [name, ...rest] = hash.replace(/^#\/?/, "").split("/");
  const screen = (SCREENS as readonly string[]).includes(name) ? (name as Screen) : "home";
  return { screen, param: rest.join("/") };
}

export function navigate(screen: Screen, param = "") {
  window.location.hash = "#/" + screen + (param ? "/" + param : "");
}

/** A share (or a shortcut) opens the app with ?title=&text=&url=: turn it into the add screen once. */
export function takeShare(): { text: string } | null {
  const q = new URLSearchParams(window.location.search);
  const text = [q.get("title"), q.get("text"), q.get("url")].filter(Boolean).join(" ").trim();
  if (!text) return null;
  window.history.replaceState(null, "", window.location.pathname + "#/add");
  return { text };
}

export function useRoute() {
  const [route, setRoute] = useState(() => parse(window.location.hash));
  useEffect(() => {
    const on = () => setRoute(parse(window.location.hash));
    window.addEventListener("hashchange", on);
    return () => window.removeEventListener("hashchange", on);
  }, []);
  return route;
}
