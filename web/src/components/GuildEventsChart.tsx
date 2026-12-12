import { useMemo, useRef, useState } from "preact/hooks";
import uPlot from "uplot";
import { fmtNum, useInView, useMetric, useZoom, view, type GuildEvents } from "../lib/metrics";
import { Card, Skeleton } from "./MetricsCharts";
import UPlot, { axis, ink, polar } from "./UPlot";

const DAY = 86400;
const utc = (ts: number) => uPlot.tzDate(new Date(ts * 1000), "Etc/UTC");
const fmtDay = (d: number) => new Date(d * 1000).toLocaleDateString(undefined, { timeZone: "UTC", year: "numeric", month: "short", day: "numeric" });

export default function GuildEventsChart() {
  const box = useRef<HTMLElement>(null);
  const { zoomed, zoomTo, reset } = useZoom();
  const { data, error, loading } = useMetric<GuildEvents>("guild-events", useInView(box), {}, zoomed);
  const v = view.value;
  const [picked, setPicked] = useState<number>();

  const plotted = useMemo(
    () => data && ([data.days, data.joins, data.leaves.map((x) => -x), data.days.map((_, i) => data.joins[i] - data.leaves[i])] as uPlot.AlignedData),
    [data],
  );

  const opts = useMemo((): Omit<uPlot.Options, "width" | "height"> => {
    const bars = uPlot.paths.bars!({ size: [0.7, 48], align: 0 });
    const count = (_u: uPlot, x: number | null) => fmtNum(x == null ? null : Math.abs(x), 0);
    return {
      tzDate: utc,
      scales: { y: { range: (_u, min, max) => { const m = Math.max(1, Math.abs(min ?? 0), Math.abs(max ?? 0)) * 1.1; return [-m, m]; } } },
      axes: [axis(), axis({ size: 48, values: (_u, vs) => vs.map((x) => fmtNum(Math.abs(x), 0)) })],
      series: [
        { value: (_u, x) => (x == null ? "–" : fmtDay(x)) },
        { label: "Joins", fill: polar.up, stroke: polar.up, width: 0, paths: bars, points: { show: false }, value: count },
        { label: "Leaves", fill: polar.down, stroke: polar.down, width: 0, paths: bars, points: { show: false }, value: count },
        { label: "Net", stroke: ink.primary, width: 2, points: { show: true, size: 8, fill: ink.primary }, value: (_u, x) => fmtNum(x, 0) },
      ],
    };
  }, []);

  const days = data?.days ?? [];
  const lastActive = days.findLast((_, i) => data!.joins[i] + data!.leaves[i] > 0);
  const day = picked !== undefined && days.includes(picked) ? picked : lastActive;
  const events = day === undefined ? [] : (data?.events ?? []).filter((e) => e.ts >= day && e.ts < day + DAY);
  const i = day === undefined ? -1 : days.indexOf(day);
  const truncated = i >= 0 && events.length < data!.joins[i] + data!.leaves[i];
  const [from, to] = zoomed ?? [v.from, v.to];
  const xRange: [number, number] = [Math.floor(from / DAY) * DAY - DAY / 2, Math.floor(to / DAY) * DAY + DAY / 2];

  return (
    <Card box={box} title="Guild joins / leaves" icon="icon-[fa6-solid--right-left]" sub="per day (UTC)">
      {error && <p class="banner">{error}</p>}
      {plotted ? (
        <>
          <div class={`transition-opacity ${loading && !v.live ? "opacity-60" : ""}`}>
            <UPlot opts={opts} data={plotted} xRange={xRange} onZoom={(a, b) => zoomTo(a, b + DAY / 2)} onReset={reset} onPick={(idx) => setPicked(days[idx])} />
          </div>
          <div class="mt-4 flex flex-wrap items-center gap-2">
            <h3 class="mt-0 mr-auto">Events{day !== undefined && ` on ${fmtDay(day)}`}</h3>
            <select class="input text-sm" value={day ?? ""} onChange={(e) => setPicked(Number(e.currentTarget.value))} aria-label="Day">
              {day === undefined && <option value="">Pick a day</option>}
              {[...days].reverse().map((d, j) => {
                const k = days.length - 1 - j;
                return <option value={d}>{fmtDay(d)} · +{data!.joins[k]} / −{data!.leaves[k]}</option>;
              })}
            </select>
          </div>
          {events.length ? (
            <div class="mt-2 max-h-80 overflow-auto">
              <table class="w-full text-sm">
                <thead><tr><th>Guild</th><th>ID</th><th>Event</th><th>Time</th></tr></thead>
                <tbody>
                  {events.map((e) => (
                    <tr>
                      <td><a href={`/guild?id=${e.guild_id}`}>{e.name || e.guild_id}</a></td>
                      <td class="muted tabular-nums">{e.guild_id}</td>
                      <td class="flex items-center gap-2">
                        <span class={e.kind === "join" ? "icon-[fa6-solid--arrow-right-to-bracket]" : "icon-[fa6-solid--arrow-right-from-bracket]"} style={{ color: e.kind === "join" ? polar.up : polar.down }} />
                        {e.kind === "join" ? "Join" : "Leave"}
                      </td>
                      <td class="tabular-nums">{new Date(e.ts * 1000).toLocaleTimeString(undefined, { hourCycle: "h23" })}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <p class="muted mt-2 text-sm">{day === undefined ? "No joins or leaves in this range." : "No events listed for this day."}</p>
          )}
          {truncated && <p class="muted mt-2 text-sm">Only the newest 1000 events are listed; this day is incomplete.</p>}
        </>
      ) : (
        !error && <Skeleton />
      )}
    </Card>
  );
}
