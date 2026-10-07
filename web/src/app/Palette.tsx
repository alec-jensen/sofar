import { useEffect, useId, useMemo, useRef, useState } from "react";
import { navigate, type Screen } from "./router";

// The command palette (ctrl or cmd + k, or "/") and the "g then a letter" chords.
// Everything in the app is reachable without a pointer.

type Command = { id: string; label: string; hint?: string; run: () => void };

const GO: { screen: Screen; label: string; chord: string }[] = [
  { screen: "home", label: "home", chord: "h" },
  { screen: "review", label: "review", chord: "r" },
  { screen: "money", label: "money", chord: "m" },
  { screen: "owed", label: "owed to you", chord: "o" },
  { screen: "search", label: "search", chord: "s" },
  { screen: "activity", label: "activity", chord: "a" },
  { screen: "bills", label: "bills and subscriptions", chord: "b" },
  { screen: "accounts", label: "accounts and data health", chord: "c" },
  { screen: "rules", label: "rules and learning", chord: "l" },
  { screen: "insights", label: "insights", chord: "i" },
  { screen: "uncategorized", label: "uncategorized", chord: "u" },
  { screen: "add", label: "add a transaction", chord: "n" },
  { screen: "buy", label: "should i buy this?", chord: "y" },
  { screen: "settings", label: "settings", chord: "," },
];

const typing = (t: EventTarget | null) => {
  const el = t as HTMLElement | null;
  return !!el && (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT" || el.isContentEditable);
};

export default function Palette() {
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [at, setAt] = useState(0);
  const id = useId();
  const input = useRef<HTMLInputElement>(null);
  const prev = useRef<HTMLElement | null>(null);

  useEffect(() => {
    let chord = 0;
    const on = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        prev.current = document.activeElement as HTMLElement | null;
        setOpen((v) => !v);
        return;
      }
      if (typing(e.target) || e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.key === "/") {
        e.preventDefault();
        prev.current = document.activeElement as HTMLElement | null;
        setOpen(true);
        return;
      }
      const now = Date.now();
      if (e.key === "g") {
        chord = now;
        return;
      }
      if (chord && now - chord < 1200) {
        const hit = GO.find((g) => g.chord === e.key);
        chord = 0;
        if (hit) navigate(hit.screen);
      }
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  }, []);

  useEffect(() => {
    if (open) {
      setQ("");
      setAt(0);
      input.current?.focus();
    } else prev.current?.focus?.();
  }, [open]);

  const commands = useMemo<Command[]>(() => {
    const text = q.trim();
    const list: Command[] = [];
    for (const g of GO) if (!text || g.label.includes(text.toLowerCase())) list.push({ id: g.screen, label: "go to " + g.label, hint: "g " + g.chord, run: () => navigate(g.screen) });
    // a screen that matches the words comes first; with no match, the words are a search
    if (text) list.splice(list.length > 0 && list.length < GO.length ? list.length : 0, 0, { id: "find", label: `search for “${text}”`, hint: "enter", run: () => navigate("search", encodeURIComponent(text)) });
    return list;
  }, [q]);

  if (!open) return null;
  const choose = (c?: Command) => {
    if (!c) return;
    setOpen(false);
    c.run();
  };
  return (
    <div className="sheet-scrim" onClick={() => setOpen(false)}>
      <div
        className="sheet palette"
        role="dialog"
        aria-modal="true"
        aria-label="command palette"
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          if (e.key === "Escape") setOpen(false);
          else if (e.key === "ArrowDown") (e.preventDefault(), setAt((a) => Math.min(a + 1, commands.length - 1)));
          else if (e.key === "ArrowUp") (e.preventDefault(), setAt((a) => Math.max(a - 1, 0)));
          else if (e.key === "Enter") (e.preventDefault(), choose(commands[at]));
        }}
      >
        <input
          ref={input}
          role="combobox"
          aria-expanded="true"
          aria-controls={id}
          aria-activedescendant={commands[at] ? `${id}-${commands[at].id}` : undefined}
          aria-label="type a command or a search"
          placeholder="go to… or search for…"
          value={q}
          onChange={(e) => (setQ(e.target.value), setAt(0))}
        />
        <ul className="list" role="listbox" id={id} aria-label="commands">
          {commands.map((c, i) => (
            <li key={c.id} id={`${id}-${c.id}`} role="option" aria-selected={i === at} className={i === at ? "palette-on" : undefined} onMouseEnter={() => setAt(i)} onClick={() => choose(c)}>
              <span className="grow">{c.label}</span>
              {c.hint && <kbd>{c.hint}</kbd>}
            </li>
          ))}
        </ul>
      </div>
    </div>
  );
}
