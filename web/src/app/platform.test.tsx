// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { applyLocale, applyTheme, setTheme } from "./theme";
import { parse, takeShare } from "./router";
import { checkPin, getLock, setLock } from "./lock";
import manifest from "../../public/manifest.webmanifest?raw";

describe("platform ux (S19.20)", () => {
  it("sets right-to-left for rtl languages and left-to-right otherwise", () => {
    for (const lang of ["ar", "he-IL", "fa", "ur-PK"]) {
      expect(applyLocale(lang)).toBe(true);
      expect(document.documentElement.getAttribute("dir")).toBe("rtl");
    }
    expect(applyLocale("en-US")).toBe(false);
    expect(document.documentElement.getAttribute("dir")).toBe("ltr");
    expect(document.documentElement.getAttribute("lang")).toBe("en-US");
  });

  it("theme: dark and light override, system follows the device", () => {
    setTheme("dark");
    expect(document.documentElement.getAttribute("data-theme")).toBe("dark");
    setTheme("light");
    expect(document.documentElement.getAttribute("data-theme")).toBe("light");
    setTheme("system");
    expect(document.documentElement.hasAttribute("data-theme")).toBe(false);
    applyTheme();
  });

  it("a share becomes the add screen once, then the query is gone", () => {
    window.history.replaceState(null, "", "/?title=Lunch&text=12.50%20at%20the%20deli");
    expect(takeShare()).toEqual({ text: "Lunch 12.50 at the deli" });
    expect(window.location.search).toBe("");
    expect(window.location.hash).toBe("#/add");
    expect(takeShare()).toBeNull();
    expect(parse(window.location.hash).screen).toBe("add");
  });

  it("the manifest declares a share target and shortcuts for review and add", () => {
    const m = JSON.parse(manifest);
    expect(m.share_target.params).toEqual({ title: "title", text: "text", url: "url" });
    expect(m.shortcuts.map((s: { url: string }) => s.url)).toEqual(["/#/review", "/#/add"]);
  });

  it("the app lock stores a salted hash, never the pin, and checks it", async () => {
    expect(getLock().enabled).toBe(false);
    setLock("4821");
    await new Promise((r) => setTimeout(r, 50));
    expect(getLock().enabled).toBe(true);
    expect(localStorage.getItem("sofar.lock")).not.toContain("4821");
    expect(await checkPin("4821")).toBe(true);
    expect(await checkPin("0000")).toBe(false);
    setLock(null);
    expect(getLock().enabled).toBe(false);
  });
});
