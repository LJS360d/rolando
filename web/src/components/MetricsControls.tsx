import { useEffect, useRef, useState } from "preact/hooks";
import flatpickr from "flatpickr";
import "flatpickr/dist/themes/dark.css";
import { http1, lastFetched, nodeErrors, nodes, presets, range, refresh, setQuery, startPolling, view } from "../lib/metrics";

// DateTimeInput is a flatpickr calendar + 24h time picker; native datetime-local
// and time inputs follow the OS locale (am/pm) and can't be forced to 24h.
function DateTimeInput({ label, value, min, max, onCommit }: { label: string; value: number; min?: number; max?: number; onCommit: (t: number) => void }) {
  const el = useRef<HTMLInputElement>(null);
  const fp = useRef<flatpickr.Instance>(undefined);
  const commit = useRef({ onCommit, value });
  commit.current = { onCommit, value };

  useEffect(() => {
    const inst = flatpickr(el.current!, {
      enableTime: true,
      time_24hr: true,
      dateFormat: "d/m/Y H:i",
      minuteIncrement: 1,
      defaultDate: value * 1000,
      onClose: ([d]) => {
        const t = d && Math.floor(d.getTime() / 1000);
        if (t && Math.floor(t / 60) !== Math.floor(commit.current.value / 60)) commit.current.onCommit(t);
      },
    });
    fp.current = inst;
    return () => inst.destroy();
  }, []);

  useEffect(() => {
    const inst = fp.current;
    if (!inst || inst.isOpen) return;
    inst.setDate(value * 1000, false);
  }, [value]);
  useEffect(() => fp.current?.set("minDate", min === undefined ? undefined : min * 1000), [min]);
  useEffect(() => fp.current?.set("maxDate", max === undefined ? undefined : max * 1000), [max]);

  return (
    <label class="flex items-center gap-1 text-sm">
      <span class="muted">{label}</span>
      <input ref={el} class="input w-[9.5rem] cursor-pointer py-1 tabular-nums" readOnly aria-label={label} />
    </label>
  );
}

const clock = (ms: number) => new Date(ms).toLocaleTimeString(undefined, { hourCycle: "h23" });

function LastUpdated() {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  const at = lastFetched.value;
  const ago = at === undefined ? 0 : Math.max(0, Math.round((now - at) / 1000));
  return (
    <span class="muted text-sm tabular-nums" title={at === undefined ? undefined : new Date(at).toString()}>
      {at === undefined ? "Loading…" : <>Last updated <span class="text-neutral-200">{clock(at)}</span> ({ago < 60 ? `${ago}s` : `${Math.floor(ago / 60)}m`} ago)</>}
    </span>
  );
}

const seg = (on: boolean) => `px-3 py-1.5 ${on ? "bg-indigo-500 text-white" : "hover:bg-white/10"}`;

export default function MetricsControls() {
  useEffect(startPolling, []);
  const r = range.value;
  const v = view.value;
  const n = nodes.value;

  const pick = (k: string) => (setQuery({ range: k, from: "", to: "" }), refresh());
  const custom = (from: number, to: number) => from < to && setQuery({ range: "custom", from: String(from), to: String(to) });

  return (
    <div class="mb-4">
      <div class="flex flex-wrap items-center gap-2">
        <div class="flex overflow-hidden rounded border border-neutral-700 text-sm" role="group" aria-label="Range">
          {Object.keys(presets).map((k) => (
            <button class={seg(r === k)} aria-pressed={r === k} onClick={() => pick(k)}>{k}</button>
          ))}
          <span class={`${seg(r === "custom")} pointer-events-none`}>Custom</span>
        </div>
        <DateTimeInput label="From" value={v.from} max={v.to} onCommit={(t) => custom(t, v.to)} />
        <DateTimeInput label="To" value={v.to} min={v.from} onCommit={(t) => custom(v.from, t)} />
        {n > 1 && (
          <select class="input py-1 text-sm" value={v.node} onChange={(e) => setQuery({ node: e.currentTarget.value })} aria-label="Node">
            <option value="">All nodes</option>
            {Array.from({ length: n }, (_, i) => <option value={i}>Node {i}</option>)}
          </select>
        )}
        {r === "1h" ? (
          <span class="muted flex items-center gap-2 text-sm"><span class="size-2 animate-pulse rounded-full bg-green-500" />Live, every 10s</span>
        ) : (
          <button class="btn flex items-center gap-2 py-1 text-sm" onClick={refresh}><span class="icon-[fa6-solid--rotate]" />Refresh</button>
        )}
        {http1.value && (
          <span class="flex items-center gap-1.5 rounded bg-amber-900/60 px-2 py-1 text-xs" title="Browsers open few HTTP/1.1 connections per origin, so parallel chart requests wait for each other.">
            <span class="icon-[fa6-solid--triangle-exclamation] text-amber-400" />API not multiplexed (HTTP/1.1): charts may queue
          </span>
        )}
        <span class="ml-auto flex flex-col items-end gap-0.5">
          <LastUpdated />
          <span class="muted text-xs">Drag on a chart to zoom it, double-click to reset</span>
        </span>
      </div>
      {Object.entries(nodeErrors.value).map(([node, err]) => <p class="banner mt-2 mb-0">Node {node} unreachable: {err}</p>)}
    </div>
  );
}
