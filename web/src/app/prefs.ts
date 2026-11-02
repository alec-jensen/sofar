import { useEffect, useState } from "react";
import { configureMotion, installFeedback, setHapticEnabled, type MotionMode } from "../motion";

// Touch feedback and motion are per device, kept in this browser like the old app did (sofar-haptics, sofar-motion).
const read = (key: string) => {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
};
const write = (key: string, value: string) => {
  try {
    localStorage.setItem(key, value);
  } catch {
    /* the choice lasts this session */
  }
};

export const getHaptics = () => read("sofar-haptics") !== "off";
export const getMotionMode = (): MotionMode => (read("sofar-motion") === "off" ? "off" : "expressive");

type Listener = () => void;
const listeners = new Set<Listener>();
export function setHapticsPref(on: boolean) {
  write("sofar-haptics", on ? "on" : "off");
  setHapticEnabled(on);
  listeners.forEach((l) => l());
}
export function setMotionPref(mode: MotionMode) {
  write("sofar-motion", mode);
  configureMotion(mode);
  listeners.forEach((l) => l());
}

/** Reads the two preferences and re-renders when either changes. */
export function usePrefs() {
  const [, tick] = useState(0);
  useEffect(() => {
    const l = () => tick((n) => n + 1);
    listeners.add(l);
    return () => void listeners.delete(l);
  }, []);
  return { haptics: getHaptics(), motion: getMotionMode() };
}

/** Wires the global touch feedback, the spring tokens and the reduced-motion listener once for the whole app. */
export function useDesignEffects() {
  useEffect(() => installFeedback(), []);
  useEffect(() => {
    setHapticEnabled(getHaptics());
    configureMotion(getMotionMode());
    const media = window.matchMedia("(prefers-reduced-motion: reduce)");
    const update = () => configureMotion(getMotionMode());
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, []);
}
