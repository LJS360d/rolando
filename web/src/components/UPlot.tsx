import { useEffect, useRef } from "preact/hooks";
import uPlot from "uplot";
import "uplot/dist/uPlot.min.css";

export const ink = { text: "#9c9c9c", grid: "#303030", axis: "#474747", primary: "#e5e5e5" };
export const palette = ["#338ced", "#e76624", "#00a888", "#d28e05"];
export const polar = { up: "#338ced", down: "#eb6263" };
export const status = { ok: "#22b35e", info: "#338ced", error: "#eb6263", warn: "#e8b512" };

export const axis = (opts: uPlot.Axis = {}): uPlot.Axis => ({
  stroke: ink.text,
  grid: { stroke: ink.grid, width: 1 },
  ticks: { stroke: ink.axis, width: 1 },
  ...opts,
});

// uPlot's default templates are 12h ({h} + {aa}); every chart renders 24h.
const fmt24 = (tpl: string) => uPlot.fmtDate(tpl.replace(/\{h\}\{aa\}/g, "{HH}:{mm}").replace(/\{h\}/g, "{HH}").replace(/\s*\{aa\}/g, ""));

type Props = {
  opts: Omit<uPlot.Options, "width" | "height">;
  data: uPlot.AlignedData;
  xRange: [number, number];
  height?: number;
  onZoom?: (from: number, to: number) => void;
  onReset?: () => void;
  onPick?: (idx: number) => void;
};

export default function UPlot({ opts, data, xRange, height = 220, onZoom, onReset, onPick }: Props) {
  const box = useRef<HTMLDivElement>(null);
  const plot = useRef<uPlot | undefined>(undefined);
  const xr = useRef(xRange);
  const cb = useRef({ onZoom, onReset, onPick });
  xr.current = xRange;
  cb.current = { onZoom, onReset, onPick };

  useEffect(() => {
    const el = box.current!;
    let dragged = false;
    const u = new uPlot(
      {
        fmtDate: fmt24,
        ...opts,
        width: el.clientWidth,
        height,
        scales: { ...opts.scales, x: { time: true, ...opts.scales?.x, range: () => xr.current } },
        cursor: { drag: { x: true, y: false, setScale: false }, ...opts.cursor },
        hooks: {
          ...opts.hooks,
          setSelect: [
            (u) => {
              const { left, width } = u.select;
              dragged = width > 4;
              if (dragged) cb.current.onZoom?.(u.posToVal(left, "x"), u.posToVal(left + width, "x"));
              u.setSelect({ left: 0, top: 0, width: 0, height: 0 }, false);
            },
          ],
        },
      },
      data,
      el,
    );
    const pick = () => (dragged ? (dragged = false) : u.cursor.idx != null && cb.current.onPick?.(u.cursor.idx));
    u.over.addEventListener("click", pick);
    u.over.addEventListener("dblclick", () => cb.current.onReset?.());
    const ro = new ResizeObserver(([e]) => u.setSize({ width: Math.floor(e.contentRect.width), height }));
    ro.observe(el);
    plot.current = u;
    return () => (ro.disconnect(), u.destroy(), (plot.current = undefined));
  }, [opts, height]);

  useEffect(() => plot.current?.setData(data), [data]);
  useEffect(() => plot.current?.setScale("x", { min: xRange[0], max: xRange[1] }), [xRange[0], xRange[1]]);

  return <div ref={box} class="w-full" />;
}
