export type Theme = "system" | "light" | "dark";

export function getTheme(): Theme {
  try {
    // the original look is light, so that is what a fresh install gets; dark and "follow my device" are opt-in
    const v = localStorage.getItem("sofar.theme");
    return v === "dark" || v === "system" ? v : "light";
  } catch {
    return "light";
  }
}

/** Applies the choice from tokens: no data-theme means follow the device. */
export function setTheme(t: Theme) {
  try {
    localStorage.setItem("sofar.theme", t);
  } catch {
    /* the choice lasts this session */
  }
  applyTheme(t);
}

export function applyTheme(t: Theme = getTheme()) {
  const root = document.documentElement;
  if (t === "system") root.removeAttribute("data-theme");
  else root.setAttribute("data-theme", t);
}

/** The locale-aware bits (S19.20): direction follows the language, and week start follows the region. */
export function applyLocale(lang = navigator.language || "en-US") {
  const root = document.documentElement;
  const rtl = /^(ar|he|fa|ur|ps|sd|yi|dv|ug)(-|$)/i.test(lang);
  root.setAttribute("dir", rtl ? "rtl" : "ltr");
  root.setAttribute("lang", lang);
  return rtl;
}
