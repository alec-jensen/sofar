import { createContext, useCallback, useContext, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { X } from "lucide-react";
import { dollars, dollarsAndCents } from "../shell/format";
import { useSheetDrag } from "../useSheetDrag";
import { useSheetFocus } from "../useSheetFocus";
import { age, type Resource } from "../data/useResource";

// ---- privacy mode: amounts hidden until tapped (S19.19) ----

const PrivacyContext = createContext<{ hidden: boolean; set: (v: boolean) => void }>({ hidden: false, set: () => {} });
export const usePrivacy = () => useContext(PrivacyContext);

export function PrivacyProvider({ children }: { children: ReactNode }) {
  const [hidden, setHidden] = useState(() => {
    try {
      return localStorage.getItem("sofar.privacy") === "1";
    } catch {
      return false;
    }
  });
  const set = useCallback((v: boolean) => {
    setHidden(v);
    try {
      localStorage.setItem("sofar.privacy", v ? "1" : "0");
    } catch {
      /* private window: the setting just lasts this session */
    }
  }, []);
  return <PrivacyContext.Provider value={{ hidden, set }}>{children}</PrivacyContext.Provider>;
}

/** An amount in cents. In privacy mode it shows dots until tapped. */
export function Money({ cents, exact = false, sign = false }: { cents: number; exact?: boolean; sign?: boolean }) {
  const { hidden } = usePrivacy();
  const [shown, setShown] = useState(false);
  const text = (sign && cents > 0 ? "+" : "") + (exact ? dollarsAndCents(cents) : dollars(cents));
  if (hidden && !shown)
    return (
      <button className="money-hidden" onClick={() => setShown(true)} aria-label="amount hidden, tap to show">
        $•••
      </button>
    );
  return <span className="money">{text}</span>;
}

// ---- toasts with undo (design brief principle 3) ----

type ToastItem = { id: number; text: string; undo?: () => void | Promise<void> };
const ToastContext = createContext<(text: string, undo?: () => void | Promise<void>) => void>(() => {});
export const useToast = () => useContext(ToastContext);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([]);
  const next = useRef(1);
  const push = useCallback((text: string, undo?: () => void | Promise<void>) => {
    const id = next.current++;
    setItems((l) => [...l.slice(-2), { id, text, undo }]);
    setTimeout(() => setItems((l) => l.filter((t) => t.id !== id)), undo ? 7000 : 5000);
  }, []);
  return (
    <ToastContext.Provider value={push}>
      {children}
      <div className="toasts" role="status" aria-live="polite">
        {items.map((t) => (
          <div className="toast" key={t.id}>
            <span>{t.text}</span>
            {t.undo && (
              <button
                className="toast-undo"
                data-h="soft"
                onClick={async () => {
                  setItems((l) => l.filter((x) => x.id !== t.id));
                  await t.undo?.();
                }}
              >
                undo
              </button>
            )}
            <button aria-label="dismiss notification" onClick={() => setItems((l) => l.filter((x) => x.id !== t.id))}>
              <X size={16} />
            </button>
          </div>
        ))}
      </div>
    </ToastContext.Provider>
  );
}

// ---- states every screen shares: loading, empty, error, offline, stale, partial ----

export function Skeleton({ rows = 3 }: { rows?: number }) {
  return (
    <div className="skeleton" role="status" aria-busy="true" aria-label="loading">
      {Array.from({ length: rows }, (_, i) => (
        <div className="skeleton-row" key={i} />
      ))}
    </div>
  );
}

export function Empty({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="empty">
      <p className="empty-title">{title}</p>
      {children && <p className="empty-body">{children}</p>}
    </div>
  );
}

/** Wraps a resource: skeleton while loading, a calm error, and an age line for cached or stale data. */
export function Async<T>({ res, children, empty }: { res: Resource<T>; children: (data: T) => ReactNode; empty?: (data: T) => boolean | string }) {
  if (res.data === undefined) {
    if (res.loading) return <Skeleton />;
    // "there is nothing to recap yet" is an empty state, not a failure: no red box, no retry
    if (!res.offline && /^(there is (nothing|no)|nothing|no) /i.test(res.error)) return <Empty title={res.error} />;
    return (
      <div className="state state-error" role="alert">
        <p>{res.offline ? "you are offline and there is nothing saved for this yet." : res.error || "something went wrong."}</p>
        <button className="button" onClick={res.reload}>
          try again
        </button>
      </div>
    );
  }
  const e = empty?.(res.data);
  return (
    <>
      {res.offline && <p className="state state-offline">offline. showing what was saved {age(res.at)}.</p>}
      {res.error && <p className="state state-error" role="alert">{res.error}</p>}
      {e ? <Empty title={typeof e === "string" ? e : "nothing here yet"} /> : children(res.data)}
    </>
  );
}

// ---- layout bits ----

export function Page({ title, children, back, actions }: { title: string; children: ReactNode; back?: ReactNode; actions?: ReactNode }) {
  return (
    <section className="page" aria-label={title}>
      <div className="page-heading">
        <div className="page-head">
          {back}
          <h1>{title}</h1>
        </div>
        {actions && <div className="heading-actions">{actions}</div>}
      </div>
      {children}
    </section>
  );
}

export function Card({ title, children, tone }: { title?: string; children: ReactNode; tone?: "warn" | "quiet" }) {
  return (
    <section className={"card ui-card" + (tone ? " card-" + tone : "")} role="group" aria-label={title}>
      {title && <h2>{title}</h2>}
      {children}
    </section>
  );
}

export function Chip({ children, on, onClick, label }: { children: ReactNode; on?: boolean; onClick?: () => void; label?: string }) {
  return (
    <button className={"chip" + (on ? " chip-on active" : "")} data-h="tick" onClick={onClick} aria-pressed={on} aria-label={label}>
      {children}
    </button>
  );
}

/** A bottom sheet: drag the handle (or the sheet) down to dismiss, escape or the scrim closes it, focus is trapped and returned. */
export function Sheet({ title, open, onClose, children }: { title: string; open: boolean; onClose: () => void; children: ReactNode }) {
  const id = useId();
  const drag = useSheetDrag(open, onClose);
  useSheetFocus(open);
  // the close function changes on every render; the key handler reads it through a ref so it is bound once per open
  const close = useRef(drag.close);
  close.current = drag.close;
  useEffect(() => {
    if (!open) return;
    const key = (e: KeyboardEvent) => e.key === "Escape" && close.current();
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [open]);
  if (!open) return null;
  return (
    <div className="design-sheet-backdrop" data-closing={drag.closing} onClick={drag.close}>
      <div className="design-sheet" role="dialog" aria-modal="true" aria-labelledby={id} data-dragging={drag.dragging} style={drag.style} {...drag.handlers} onClick={(e) => e.stopPropagation()}>
        <div className="history-sheet-handle" aria-hidden="true" />
        <div className="design-sheet-title">
          <h2 id={id}>{title}</h2>
          <button aria-label="close" data-h="manual" onClick={drag.close}>
            <X size={20} />
          </button>
        </div>
        {children}
      </div>
    </div>
  );
}

/** Not colour alone: a status is a word and a mark. */
export function Status({ kind, children }: { kind: "ok" | "warn" | "bad"; children: ReactNode }) {
  const mark = kind === "ok" ? "✓" : kind === "warn" ? "!" : "×";
  return (
    <span className={"status status-" + kind}>
      <span aria-hidden="true">{mark}</span> {children}
    </span>
  );
}

export const CATEGORY_LABEL = (id: string | null | undefined, groups: { categories: { id: string; name: string }[] }[] | undefined) => {
  if (!id) return "uncategorized";
  for (const g of groups ?? []) for (const c of g.categories) if (c.id === id) return c.name;
  return id.replace(/_/g, " ");
};

/** An on/off switch in the old look. The press itself gives the toggle haptic through the global feedback layer. */
export function Switch({ on, onChange, label }: { on: boolean; onChange: (next: boolean) => void; label: string }) {
  return (
    <button type="button" role="switch" aria-checked={on} aria-label={label} data-h={on ? "toggleOff" : "toggle"} className={`design-rule-switch ${on ? "on" : ""}`} onClick={() => onChange(!on)}>
      <span />
    </button>
  );
}

/** Two or three exclusive choices as a segmented control. */
export function Segmented<T extends string>({ value, options, onChange, label }: { value: T; options: { id: T; label: string }[]; onChange: (v: T) => void; label: string }) {
  return (
    <div className="segmented" role="radiogroup" aria-label={label} data-active={Math.max(0, options.findIndex((o) => o.id === value))}>
      {options.map((o) => (
        <button key={o.id} type="button" role="radio" aria-checked={value === o.id} data-h="tick" className={value === o.id ? "active" : ""} onClick={() => onChange(o.id)}>
          {o.label}
        </button>
      ))}
    </div>
  );
}
