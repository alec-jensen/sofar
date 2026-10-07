import { useId } from "react";

export type Tree = { id: string; name: string; percent: number; stage: string; plaque?: string };
export type GroveData = {
  season: string;
  health: string;
  level: number;
  level_name: string;
  growth: number;
  next_level_at: number;
  growth_ring: number;
  trees: Tree[];
  greenhouse: { percent: number; months_cover: number; regrowing: boolean };
  flower_patch_pct: number;
  seed_beds: { name: string; percent: number }[];
  hedge: number;
  seeds_waiting: boolean;
  sprouts: number;
  clearing_pct: number | null;
  description: string;
};

// A small stable hash, so the same goal is always drawn the same way.
function hash(s: string): number {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
  return h >>> 0;
}
const rnd = (seed: number, n: number) => ((Math.imul(seed + n * 2654435761, 2246822519) >>> 0) % 1000) / 1000;

const SEASON: Record<string, { sky: string; leaf: string }> = {
  spring: { sky: "#e8f3e4", leaf: "#6aa56f" },
  summer: { sky: "#eef4e0", leaf: "#4f8f58" },
  autumn: { sky: "#f4eadb", leaf: "#b98c4a" },
  winter: { sky: "#e9eef0", leaf: "#7f9a8f" },
};

/** The grove as procedural SVG: derived from real state and stable ids, no assets. */
export function GroveArt({ g, animate, hideAmounts }: { g: GroveData; animate: boolean; hideAmounts?: boolean }) {
  const title = useId();
  const sea = SEASON[g.season] ?? SEASON.summer;
  const trees = g.trees.slice(0, 8);
  return (
    <svg className={"grove-art" + (animate ? " grove-animate" : "")} viewBox="0 0 400 260" role="img" aria-labelledby={title}>
      <title id={title}>{g.description}</title>
      <rect width="400" height="260" rx="18" fill={sea.sky} />
      <rect y="190" width="400" height="70" fill="#a9c79a" opacity=".55" />
      {g.greenhouse.percent > 0 && (
        <g aria-hidden="true" transform="translate(300 120)">
          <rect width="80" height="64" rx="6" fill="none" stroke="#5d7a68" strokeWidth="2" />
          <rect x="3" y={61 - (58 * g.greenhouse.percent) / 100} width="74" height={(58 * g.greenhouse.percent) / 100} rx="3" fill={g.greenhouse.regrowing ? "#9db8a5" : sea.leaf} opacity=".8" />
        </g>
      )}
      {trees.map((t, i) => {
        const seed = hash(t.id);
        const x = 30 + i * 40 + rnd(seed, 1) * 10;
        const h = 18 + (t.stage === "mature" ? 70 : (t.percent / 100) * 60);
        const pruned = t.stage === "pruned";
        const wild = t.stage === "wild" || t.stage === "retired";
        return (
          <g key={t.id} aria-hidden="true" transform={`translate(${x} ${190})`}>
            <rect x="-3" y={-h} width="6" height={h} fill="#7a5f45" />
            <circle cy={-h} r={wild ? 10 : 12 + (h / 90) * 14} fill={pruned ? "#9aa7a0" : sea.leaf} opacity={wild ? 0.5 : 1} />
            {t.stage === "mature" && (
              <g>
                <rect x="-16" y="8" width="32" height="10" rx="2" fill="#f7f3e8" stroke="#bdb59f" />
                <text x="0" y="16" fontSize="6" textAnchor="middle" fill="#4a5a50">
                  {t.plaque?.slice(0, 10)}
                </text>
              </g>
            )}
          </g>
        );
      })}
      {Array.from({ length: Math.round(g.flower_patch_pct / 12) }).map((_, i) => (
        <circle key={i} aria-hidden="true" cx={30 + rnd(7, i) * 240} cy={218 + rnd(11, i) * 28} r="3" fill={["#e7a8b5", "#f1d27a", "#b9a6e0"][i % 3]} />
      ))}
      {g.seeds_waiting && (
        <g aria-hidden="true">
          {[0, 1, 2, 3, 4].map((i) => (
            <ellipse key={i} cx={20 + i * 9} cy={246 - (i % 2) * 4} rx="3" ry="2" fill="#8c6b3f" />
          ))}
        </g>
      )}
      {Array.from({ length: Math.min(g.sprouts, 6) }).map((_, i) => (
        <path key={i} aria-hidden="true" d={`M${190 + i * 12} 244 q0 -12 5 -14 q-1 8 -5 14`} fill="#7fb58a" />
      ))}
      {g.hedge > 0 && <rect aria-hidden="true" x="150" y="186" width={Math.min(120, 20 + g.hedge * 14)} height="12" rx="6" fill={sea.leaf} opacity=".8" />}
      {g.growth_ring > 0 && <circle aria-hidden="true" cx="30" cy="190" r={8 + Math.min(g.growth_ring, 12)} fill="none" stroke="#c9b58b" strokeWidth="1.5" opacity=".7" />}
      {!hideAmounts && (
        <text x="200" y="22" textAnchor="middle" fontSize="12" fill="#4a5a50" aria-hidden="true">
          {g.level_name}
        </text>
      )}
    </svg>
  );
}
