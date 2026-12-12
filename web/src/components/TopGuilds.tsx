import { useRef } from "preact/hooks";
import { params, setQuery, useInView, useMetric, view, type TopBy, type TopGuilds as Top } from "../lib/metrics";
import { Card } from "./MetricsCharts";

const cols: { by: TopBy; label: string }[] = [
  { by: "recv", label: "Messages received" },
  { by: "replies", label: "Replies sent" },
  { by: "commands", label: "Slash commands" },
];

export default function TopGuilds() {
  const box = useRef<HTMLElement>(null);
  const p = params.value.get("by");
  const by: TopBy = p === "replies" || p === "commands" ? p : "recv";
  const { data, error, loading } = useMetric<Top>("top-guilds", useInView(box), { by });
  const rows = data?.rows ?? [];

  return (
    <Card box={box} title="Top guilds" icon="icon-[fa6-solid--ranking-star]"
      actions={
        <div class="flex overflow-hidden rounded border border-neutral-700 text-sm" role="group" aria-label="Rank by">
          {cols.map((c) => (
            <button class={`px-3 py-1 ${c.by === by ? "bg-indigo-500 text-white" : "hover:bg-white/10"}`} aria-pressed={c.by === by} onClick={() => setQuery({ by: c.by })}>
              {c.label}
            </button>
          ))}
        </div>
      }>
      {error && <p class="banner">{error}</p>}
      <div class={`overflow-x-auto transition-opacity ${loading && data && !view.value.live ? "opacity-60" : ""}`}>
        <table class="w-full text-sm">
          <thead>
            <tr>
              <th>Name</th>
              <th>ID</th>
              {cols.map((c) => <th class={`text-right ${c.by === by ? "text-neutral-100" : "muted"}`}>{c.label}</th>)}
            </tr>
          </thead>
          <tbody>
            {data
              ? rows.map((r) => (
                  <tr>
                    <td><a href={`/guild?id=${r.guild_id}`}>{r.name || r.guild_id}</a></td>
                    <td class="muted tabular-nums">{r.guild_id}</td>
                    {cols.map((c) => <td class={`text-right tabular-nums ${c.by === by ? "font-semibold" : ""}`}>{r[c.by].toLocaleString()}</td>)}
                  </tr>
                ))
              : !error &&
                Array.from({ length: 5 }, () => (
                  <tr>
                    <td colSpan={5}><div class="h-5 animate-pulse rounded bg-neutral-800" /></td>
                  </tr>
                ))}
            {data && !rows.length && (
              <tr>
                <td colSpan={5} class="muted text-center">No activity in this range</td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
    </Card>
  );
}
