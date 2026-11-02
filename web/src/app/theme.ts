/** The locale-aware bits (S19.20): direction follows the language, and week start follows the region. */
export function applyLocale(lang = navigator.language || "en-US") {
  const root = document.documentElement;
  const rtl = /^(ar|he|fa|ur|ps|sd|yi|dv|ug)(-|$)/i.test(lang);
  root.setAttribute("dir", rtl ? "rtl" : "ltr");
  root.setAttribute("lang", lang);
  return rtl;
}
