import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, get } from "./client";
import { cacheGet, cacheSet } from "./cache";
import { onChange } from "./sync";

export type Resource<T> = {
  data?: T;
  /** When the data was fetched, so the screen can say how old it is. */
  at?: number;
  loading: boolean;
  error: string;
  /** True when what is shown came from the cache because the server could not be reached. */
  offline: boolean;
  reload: () => void;
};

/**
 * Stale-while-revalidate for a GET: show the cached copy at once, then replace
 * it with the server's. Refetches when the sync layer says something changed.
 * Numbers are never edited locally: they are replaced by what the server sends.
 */
export function useResource<T>(path: string | null): Resource<T> {
  const [state, setState] = useState<{ data?: T; at?: number; loading: boolean; error: string; offline: boolean }>({ loading: path !== null, error: "", offline: false });
  const seq = useRef(0);

  const load = useCallback(async () => {
    if (path === null) return;
    const mine = ++seq.current;
    const cached = await cacheGet<T>(path);
    if (mine === seq.current && cached) setState((s) => ({ ...s, data: cached.value, at: cached.at, loading: s.data === undefined }));
    try {
      const fresh = await get<T>(path);
      const entry = await cacheSet(path, fresh);
      if (mine === seq.current) setState({ data: fresh, at: entry.at, loading: false, error: "", offline: false });
    } catch (e) {
      if (mine !== seq.current) return;
      const offline = e instanceof ApiError && e.offline;
      setState((s) => ({ ...s, loading: false, offline, error: offline && s.data !== undefined ? "" : e instanceof Error ? e.message : "something went wrong." }));
    }
  }, [path]);

  useEffect(() => {
    void load();
    return onChange(() => void load());
  }, [load]);

  return { ...state, reload: () => void load() };
}

/** "just now", "5 minutes ago", "3 hours ago": how old a cached number is. */
export function age(at: number | undefined, now = Date.now()): string {
  if (at === undefined) return "";
  const s = Math.max(0, Math.round((now - at) / 1000));
  if (s < 45) return "just now";
  if (s < 3600) return `${Math.round(s / 60)} minutes ago`;
  if (s < 86400) return `${Math.round(s / 3600)} hours ago`;
  return `${Math.round(s / 86400)} days ago`;
}
