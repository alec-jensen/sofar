import { ArrowRight } from "lucide-react";
import { navigate, type Screen } from "../app/router";
import { Page } from "../app/ui";

type Link = { screen: Screen; title: string; hint: string };

// Everything that has no slot of its own in the sidebar lives here, grouped the way the old tools page grouped its setup links.
const GROUPS: { label: string; links: Link[] }[] = [
  {
    label: "your money",
    links: [
      { screen: "uncategorized", title: "uncategorized", hint: "money waiting for a job" },
      { screen: "cover", title: "cover an overspend", hint: "choose where it comes from" },
      { screen: "owed", title: "owed to you", hint: "repayments and what is expected" },
      { screen: "bills", title: "bills and subscriptions", hint: "what repeats and what is coming up" },
      { screen: "networth", title: "net worth", hint: "accounts, debts and trends" },
      { screen: "debts", title: "debts", hint: "balances and payoff paths" },
      { screen: "holdings", title: "investments", hint: "balances only, never part of the plan" },
      { screen: "targets", title: "soft targets", hint: "gentle limits that never block you" },
      { screen: "trips", title: "trips", hint: "set money aside for something coming" },
      { screen: "tax", title: "tax", hint: "set aside what you will owe" },
    ],
  },
  {
    label: "look back",
    links: [
      { screen: "search", title: "search and bulk edit", hint: "find anything, fix many at once" },
      { screen: "reports", title: "reports", hint: "saved and one-off views" },
      { screen: "recap", title: "how the month went", hint: "a calm summary of last month" },
      { screen: "insights", title: "insights", hint: "patterns worth a look" },
      { screen: "alerts", title: "alerts", hint: "what needs your attention" },
      { screen: "orders", title: "order history", hint: "what was in the orders" },
      { screen: "receipts", title: "receipts", hint: "attach the paper trail" },
      { screen: "grove", title: "grove", hint: "a quiet picture of your progress" },
    ],
  },
  {
    label: "setup",
    links: [
      { screen: "add", title: "add a transaction", hint: "for cash and anything the bank missed" },
      { screen: "import", title: "import a file", hint: "bring in history from a statement" },
      { screen: "rules", title: "rules and learning", hint: "what sofar remembers from your reviews" },
      { screen: "dashboard", title: "home layout", hint: "choose what home shows" },
      { screen: "accounts", title: "accounts and data health", hint: "connections and balances" },
      { screen: "onboarding", title: "set up again", hint: "walk through the first steps once more" },
      { screen: "data", title: "your data", hint: "export, backup and delete" },
      { screen: "access", title: "access and security", hint: "sessions, tokens and sign-in" },
      { screen: "settings", title: "settings", hint: "preferences and security" },
    ],
  },
];

export default function Tools() {
  return (
    <Page title="tools">
      <div className="calc-layout">
        <button className="calc-buy-link" onClick={() => navigate("buy")}>
          <span>
            <strong>should i buy this?</strong>
            <small>a quick gut-check before you tap pay</small>
          </span>
          <span className="calc-buy-input">
            what’s it cost? <ArrowRight size={17} aria-hidden="true" />
          </span>
        </button>
        {GROUPS.map((g) => (
          <section key={g.label} aria-label={g.label}>
            <span className="calc-section-label">{g.label}</span>
            <div className="calc-setup-links">
              {g.links.map((l) => (
                <button key={l.screen + l.title} onClick={() => navigate(l.screen)}>
                  <span>
                    <strong>{l.title}</strong>
                    <small>{l.hint}</small>
                  </span>
                  <ArrowRight size={18} aria-hidden="true" />
                </button>
              ))}
            </div>
          </section>
        ))}
      </div>
    </Page>
  );
}
