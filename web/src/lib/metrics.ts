import { computed, effect, signal } from "@preact/signals";
import type { RefObject } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import { api, browser } from "./api";

type Base = { nodes: number; errors?: Record<string, string> };

export type SeriesKey = "recv" | "stored" | "sent" | "empty" | "gen_error" | "send_error" | "error" | "total" | "errors" | "active" | "p50" | "p95" | "p99" | "count";

export type Series = Base & { step: number; ts: number[]; series: Partial<Record<SeriesKey, (number | null)[]>> };

export type GuildEvent = { ts: number; guild_id: string; name: string; kind: "join" | "leave" };
export type GuildEvents = Base & { days: number[]; joins: number[]; leaves: number[]; events: GuildEvent[] };

export type TopRow = { guild_id: string; name: string; recv: number; replies: number; commands: number };
export type TopGuilds = Base & { rows: TopRow[] };

export type SeriesChart = "messages" | "replies" | "reactions" | "commands" | "train" | "latency";
export type LatencyKind = "stored" | "gen" | "cmd";
export type TopBy = "recv" | "replies" | "commands";
export type Range = "1h" | "24h" | "7d" | "custom";

export const presets: Record<Exclude<Range, "custom">, number> = { "1h": 3600, "24h": 86400, "7d": 7 * 86400 };
const POLL_MS = 10_000;

export const query = signal(browser ? location.search.slice(1) : "");
export const params = computed(() => new URLSearchParams(query.value));
if (browser) effect(() => history.replaceState(null, "", query.value ? `?${query.value}` : location.pathname));

export function setQuery(patch: Record<string, string>) {
  const p = new URLSearchParams(query.value);
  for (const [k, v] of Object.entries(patch)) v === "" ? p.delete(k) : p.set(k, v);
  query.value = p.toString();
}

const now = () => Math.floor(Date.now() / 1000);

// clock is the shared `to` of every chart: a poll moves t, a refresh also bumps gen so charts refetch from scratch.
const clock = signal({ t: now(), gen: 0 });
export const refresh = () => (clock.value = { t: now(), gen: clock.value.gen + 1 });
const poll = () => (clock.value = { ...clock.value, t: now() });

export const range = computed((): Range => {
  const r = params.value.get("range");
  return r === "24h" || r === "7d" || r === "custom" ? r : "1h";
});

export type View = { from: number; to: number; node: string; live: boolean; key: string };

export const view = computed((): View => {
  const p = params.value;
  const r = range.value;
  const node = p.get("node") ?? "";
  const { t, gen } = clock.value;
  if (r === "custom") {
    const from = Number(p.get("from")) || t - 3600;
    const to = Number(p.get("to")) || t;
    return { from, to, node, live: false, key: `custom|${from}|${to}|${node}|${gen}` };
  }
  return { from: t - presets[r], to: t, node, live: r === "1h", key: `${r}|${node}|${gen}` };
});

// startPolling advances the 1h window every 10s while the tab is visible.
export function startPolling() {
  const tick = () => range.value === "1h" && !document.hidden && poll();
  const t = setInterval(tick, POLL_MS);
  document.addEventListener("visibilitychange", tick);
  return () => (clearInterval(t), document.removeEventListener("visibilitychange", tick));
}

export const nodes = signal(1);
const errorsBy = signal<Record<string, Record<string, string>>>({});
export const nodeErrors = computed(() => Object.assign({}, ...Object.values(errorsBy.value)) as Record<string, string>);
export const http1 = signal(false);
export const lastFetched = signal<number | undefined>(undefined);

// checkProtocol flags metrics requests served over HTTP/1.1; empty nextHopProtocol means unknown.
function checkProtocol() {
  if (http1.value) return;
  http1.value = performance
    .getEntriesByType("resource")
    .some((e) => e.name.includes("/api/admin/metrics/") && (e as PerformanceResourceTiming).nextHopProtocol === "http/1.1");
}

export async function metrics<T extends Base>(chart: string, q: Record<string, string | number | undefined>, source = chart): Promise<T> {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(q)) if (v !== undefined && v !== "") p.set(k, String(v));
  try {
    const r = await api<T>("GET", `/admin/metrics/${chart}?${p}`);
    lastFetched.value = Date.now();
    nodes.value = Math.max(nodes.value, r.nodes || 1);
    errorsBy.value = { ...errorsBy.value, [source]: r.errors ?? {} };
    return r;
  } finally {
    setTimeout(checkProtocol);
  }
}

// mergeSeries replaces held buckets from `since` on with the fresh ones, then drops buckets before `from`.
export function mergeSeries(held: Series, fresh: Series, since: number, from: number): Series {
  const keep = held.ts.findIndex((t) => t >= since);
  const cut = keep < 0 ? held.ts.length : keep;
  const ts = [...held.ts.slice(0, cut), ...fresh.ts];
  const start = ts.findIndex((t) => t >= from);
  const drop = start < 0 ? ts.length : start;
  const series: Series["series"] = {};
  for (const k of new Set([...Object.keys(held.series), ...Object.keys(fresh.series)]) as Set<SeriesKey>) {
    const h = held.series[k] ?? held.ts.map(() => null);
    const f = fresh.series[k] ?? fresh.ts.map(() => null);
    series[k] = [...h.slice(0, cut), ...f].slice(drop);
  }
  return { ...fresh, ts: ts.slice(drop), series };
}

// useInView latches true once el comes near the viewport.
export function useInView(el: RefObject<HTMLElement | null>) {
  const [seen, setSeen] = useState(false);
  useEffect(() => {
    if (seen || !el.current) return;
    const io = new IntersectionObserver((es) => es.some((e) => e.isIntersecting) && setSeen(true), { rootMargin: "200px" });
    io.observe(el.current);
    return () => io.disconnect();
  }, [seen]);
  return seen;
}

export type Loaded<T> = { data?: T; error?: string; loading: boolean };

// useLoaded runs once visible and on every view change, keeping the last data while the next request runs.
// run gets the held data and whether it belongs to the same view (so a poll can be incremental).
// zoomed overrides the window for one chart; it stays fixed (no polling) until reset.
function useLoaded<T>(visible: boolean, key: string, run: (v: View, held: T | undefined, sameKey: boolean) => Promise<T>, zoomed?: Zoom): Loaded<T> {
  const g = view.value;
  const v = zoomed ? { ...g, from: zoomed[0], to: zoomed[1], live: false, key: `zoom|${zoomed[0]}|${zoomed[1]}|${g.key}` } : g;
  const [state, setState] = useState<Loaded<T>>({ loading: false });
  const held = useRef<{ key: string; data: T }>(undefined);
  const fullKey = `${v.key}|${key}`;
  useEffect(() => {
    if (!visible) return;
    let stale = false;
    const prev = held.current;
    setState((s) => ({ ...s, loading: true }));
    run(v, prev?.data, prev?.key === fullKey).then(
      (data) => {
        if (stale) return;
        held.current = { key: fullKey, data };
        setState({ data, loading: false });
      },
      (e: Error) => !stale && setState((s) => ({ data: prev?.key === fullKey ? s.data : undefined, error: e.message, loading: false })),
    );
    return () => void (stale = true);
  }, [visible, fullKey, v.from, v.to]);
  return state;
}

export type Zoom = [number, number] | undefined;

// useZoom is one chart's drag-zoom window, dropped when the global range or node changes.
export function useZoom() {
  const [zoomed, setZoomed] = useState<Zoom>(undefined);
  const base = view.value.key.replace(/\|\d+$/, "");
  useEffect(() => setZoomed(undefined), [base]);
  const zoomTo = (from: number, to: number) => to - from >= 60 && setZoomed([Math.floor(from), Math.ceil(to)]);
  return { zoomed, zoomTo, reset: () => setZoomed(undefined) };
}

export function useSeries(chart: SeriesChart, visible: boolean, extra: Record<string, string> = {}, zoomed?: Zoom) {
  const extraKey = new URLSearchParams(extra).toString();
  return useLoaded<Series>(visible, extraKey, async (v, held, same) => {
    const since = v.live && same && held?.ts.length ? held.ts[held.ts.length - 1] : undefined;
    const r = await metrics<Series>(chart, { from: v.from, to: v.to, since, node: v.node, ...extra });
    return since !== undefined && held ? mergeSeries(held, r, since, v.from) : r;
  }, zoomed);
}

export function useMetric<T extends Base>(chart: string, visible: boolean, extra: Record<string, string> = {}, zoomed?: Zoom) {
  const extraKey = new URLSearchParams(extra).toString();
  return useLoaded<T>(visible, extraKey, (v) => metrics<T>(chart, { from: v.from, to: v.to, node: v.node, ...extra }), zoomed);
}

export function rate(xs: (number | null)[] | undefined, n: number, div: number) {
  return (xs ?? Array<null>(n).fill(null)).map((x) => (x == null ? null : x / div));
}

export const fmtNum = (v: number | null | undefined, digits = 2) =>
  v == null ? "–" : v.toLocaleString(undefined, { maximumFractionDigits: Math.abs(v) >= 100 ? 0 : digits });
