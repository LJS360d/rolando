import { useMemo, useRef } from "preact/hooks";
import type { ComponentChildren, RefObject } from "preact";
import uPlot from "uplot";
import { fmtNum, params, rate, setQuery, useInView, useSeries, useZoom, view, type LatencyKind, type SeriesChart, type SeriesKey } from "../lib/metrics";
import UPlot, { axis, palette, status } from "./UPlot";

const HEIGHT = 220;

export function Card(props: { title: string; icon: string; sub?: string; actions?: ComponentChildren; children: ComponentChildren; box?: RefObject<HTMLElement | null> }) {
  return (
    <section ref={props.box} class="card min-w-0">
      <div class="mb-3 flex flex-wrap items-center gap-2">
        <h2 class="mb-0 mr-auto flex items-center gap-2 text-lg">
          <span class={`${props.icon} text-indigo-400`} />
          {props.title}
          {props.sub && <span class="muted text-sm font-normal">{props.sub}</span>}
        </h2>
        {props.actions}
      </div>
      {props.children}
    </section>
  );
}

export const Skeleton = ({ h = HEIGHT }: { h?: number }) => <div class="animate-pulse rounded bg-neutral-800" style={{ height: `${h}px` }} />;

export const yFrom0: uPlot.Scale.Range = (_u, _min, max) => [0, max == null || max <= 0 ? 1 : max * 1.1];

type Spec = {
  chart: SeriesChart;
  title: string;
  icon: string;
  unit: string;
  lines: { key: SeriesKey; label: string; color?: string }[];
  divisor: (step: number) => number;
  stacked?: boolean;
  stepped?: boolean;
  extra?: Record<string, string>;
  actions?: ComponentChildren;
};

function TimeChart(spec: Spec) {
  const box = useRef<HTMLElement>(null);
  const visible = useInView(box);
  const { zoomed, zoomTo, reset } = useZoom();
  const { data, error, loading } = useSeries(spec.chart, visible, spec.extra, zoomed);
  const v = view.value;
  const xRange: [number, number] = zoomed ?? [v.from, v.to];
  const raw = useRef<(number | null)[][]>([]);

  const plotted = useMemo(() => {
    if (!data) return undefined;
    const n = data.ts.length;
    const div = spec.divisor(data.step || 1);
    const ys = spec.lines.map((l) => rate(data.series[l.key], n, div));
    raw.current = ys;
    if (!spec.stacked) return [data.ts, ...ys] as uPlot.AlignedData;
    const acc = Array<number>(n).fill(0);
    return [data.ts, ...ys.map((y) => y.map((x, i) => (acc[i] += x ?? 0)))] as uPlot.AlignedData;
  }, [data]);

  const opts = useMemo((): Omit<uPlot.Options, "width" | "height"> => {
    const fmt = (_u: uPlot, v: number | null, si: number, idx: number | null) =>
      idx == null ? "–" : `${fmtNum(spec.stacked ? raw.current[si - 1]?.[idx] : v)}${spec.unit}`;
    return {
      scales: { y: { range: yFrom0 } },
      axes: [axis(), axis({ size: 56, values: (_u, vs) => vs.map((x) => fmtNum(x)) })],
      series: [
        {},
        ...spec.lines.map((l, i) => ({
          label: l.label,
          stroke: l.color ?? palette[i],
          width: 2,
          fill: spec.stacked ? `${l.color ?? palette[i]}66` : undefined,
          paths: spec.stepped || spec.stacked ? uPlot.paths.stepped!({ align: 1 }) : undefined,
          points: { show: false },
          value: fmt,
        })),
      ],
      bands: spec.stacked ? spec.lines.slice(1).map((_, i) => ({ series: [i + 2, i + 1] as [number, number] })) : undefined,
    };
  }, []);

  return (
    <Card box={box} title={spec.title} icon={spec.icon} sub={spec.unit.trim()} actions={spec.actions}>
      {error && <p class="banner">{error}</p>}
      {plotted ? (
        <div class={`relative transition-opacity ${loading && (zoomed || !v.live) ? "opacity-60" : ""}`}>
          <UPlot opts={opts} data={plotted} xRange={xRange} height={HEIGHT} onZoom={zoomTo} onReset={reset} />
          {!data!.ts.length && <p class="muted pointer-events-none absolute inset-x-0 top-20 text-center">No data in this range</p>}
        </div>
      ) : (
        !error && <Skeleton />
      )}
    </Card>
  );
}

const perSec = (step: number) => step;
const perMin = (step: number) => step / 60;
const unscaled = () => 1;

export const MessagesChart = () => (
  <TimeChart chart="messages" title="Messages" icon="icon-[fa6-solid--message]" unit=" /s" divisor={perSec}
    lines={[{ key: "recv", label: "Messages received" }, { key: "stored", label: "Messages stored" }]} />
);

export const RepliesChart = () => (
  <TimeChart chart="replies" title="Replies" icon="icon-[fa6-solid--reply]" unit=" /s" divisor={perSec} stacked
    lines={[{ key: "sent", label: "Replies sent", color: status.ok }, { key: "empty", label: "Empty generation", color: status.info }, { key: "gen_error", label: "Generation error", color: status.error }, { key: "send_error", label: "Send error", color: status.warn }]} />
);

export const ReactionsChart = () => (
  <TimeChart chart="reactions" title="Reactions" icon="icon-[fa6-solid--face-smile]" unit=" /s" divisor={perSec}
    lines={[{ key: "sent", label: "Reactions added" }, { key: "error", label: "Reaction errors" }]} />
);

const kinds: { k: LatencyKind; label: string }[] = [
  { k: "stored", label: "Messages stored" },
  { k: "gen", label: "Message generation" },
  { k: "cmd", label: "Slash commands" },
];

export function LatencyChart() {
  const p = params.value.get("kind");
  const kind: LatencyKind = p === "gen" || p === "cmd" ? p : "stored";
  return (
    <TimeChart chart="latency" title="Latency" icon="icon-[fa6-solid--stopwatch]" unit=" ms" divisor={unscaled} extra={{ kind }}
      lines={[{ key: "p50", label: "p50" }, { key: "p95", label: "p95" }, { key: "p99", label: "p99" }]}
      actions={
        <select class="input text-sm" value={kind} onChange={(e) => setQuery({ kind: e.currentTarget.value })} aria-label="Latency kind">
          {kinds.map((o) => <option value={o.k}>{o.label}</option>)}
        </select>
      } />
  );
}

export const CommandsChart = () => (
  <TimeChart chart="commands" title="Slash commands" icon="icon-[fa6-solid--terminal]" unit=" /min" divisor={perMin}
    lines={[{ key: "total", label: "Commands run" }, { key: "errors", label: "Command errors" }]} />
);

export const TrainChart = () => (
  <TimeChart chart="train" title="Active /train runs" icon="icon-[fa6-solid--graduation-cap]" unit="" divisor={unscaled} stepped
    lines={[{ key: "active", label: "Active /train runs" }]} />
);
