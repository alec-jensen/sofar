import type { ReactNode } from "react";
import { useResource } from "../data/useResource";
import { celebrationLevel } from "./Grove";

/**
 * The small moment when the review queue empties. How big it is comes from the dial in the grove settings; at 0, or when
 * the device asks for reduced motion, it does not move at all. It is a reward for finishing, never a reason to rush.
 */
export function Celebrate({ children }: { children: ReactNode }) {
  const play = useResource<{ level: string; settings?: { intensity: number } }>("/play");
  const on = play.data && play.data.level !== "off";
  const level = on ? celebrationLevel(play.data?.settings?.intensity ?? 0) : 0;
  return (
    <div className={level > 0 ? `celebrate celebrate-${Math.min(3, Math.round(level))}` : "celebrate-none"} data-celebration={level}>
      {children}
    </div>
  );
}
