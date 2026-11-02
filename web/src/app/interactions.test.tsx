// @vitest-environment jsdom
// The gestures and touch feedback the original app had, kept as they were (docs/adr/0021).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { emitHaptic, installFeedback, setHapticEnabled } from "../motion";
import { usePullToSync } from "../usePullToSync";
import { Sheet } from "./ui";
import { getHaptics, setHapticsPref, getMotionMode, setMotionPref } from "./prefs";

const pointer = (el: Element, type: string, init: { clientX?: number; clientY?: number } = {}) => {
  const e = new MouseEvent(type, { bubbles: true, cancelable: true, clientX: init.clientX ?? 0, clientY: init.clientY ?? 0 });
  Object.assign(e, { pointerId: 1, pointerType: "touch" });
  act(() => void el.dispatchEvent(e));
};

describe("touch feedback", () => {
  let vibrate: ReturnType<typeof vi.fn>;
  let stop: () => void;
  beforeEach(() => {
    vibrate = vi.fn(() => true);
    Object.defineProperty(navigator, "vibrate", { configurable: true, value: vibrate });
    setHapticEnabled(true);
    stop = installFeedback();
  });
  afterEach(() => {
    stop();
    // @ts-expect-error the property is removed again so other tests see a device without vibration
    delete navigator.vibrate;
  });

  it("a press on a button pulses once, and a named feedback on the element picks the pattern", () => {
    render(
      <div>
        <button>plain</button>
        <button data-h="success">confirm</button>
      </div>,
    );
    pointer(screen.getByText("plain"), "pointerdown");
    expect(vibrate).toHaveBeenCalledTimes(1);
    const plain = vibrate.mock.calls[0][0] as number[];
    pointer(screen.getByText("confirm"), "pointerdown");
    expect(vibrate).toHaveBeenCalledTimes(2);
    const success = vibrate.mock.calls[1][0] as number[];
    expect(success.length).toBeGreaterThan(plain.length); // success is a two-pulse pattern
  });

  it("does nothing on a disabled control or when touch feedback is off, and never throws where vibration is missing", () => {
    render(
      <div>
        <button disabled>nope</button>
        <button>yes</button>
      </div>,
    );
    pointer(screen.getByText("nope"), "pointerdown");
    expect(vibrate).not.toHaveBeenCalled();
    setHapticEnabled(false);
    pointer(screen.getByText("yes"), "pointerdown");
    expect(vibrate).not.toHaveBeenCalled();
    setHapticEnabled(true);
    // @ts-expect-error simulating a device with no vibration support
    delete navigator.vibrate;
    expect(() => emitHaptic("success")).not.toThrow();
  });

  it("the settings preferences persist and switch the feedback", () => {
    setHapticsPref(false);
    expect(getHaptics()).toBe(false);
    expect(localStorage.getItem("sofar-haptics")).toBe("off");
    emitHaptic("tap");
    expect(vibrate).not.toHaveBeenCalled();
    setHapticsPref(true);
    expect(getHaptics()).toBe(true);
    setMotionPref("off");
    expect(getMotionMode()).toBe("off");
    expect(document.documentElement.dataset.motion).toBe("off");
    setMotionPref("expressive");
    expect(getMotionMode()).toBe("expressive");
  });
});

describe("sheet drag to dismiss", () => {
  it("dragging the sheet down past the threshold closes it, with the close feedback", async () => {
    const vibrate = vi.fn(() => true);
    Object.defineProperty(navigator, "vibrate", { configurable: true, value: vibrate });
    setHapticEnabled(true);
    const onClose = vi.fn();
    render(
      <Sheet title="filters" open onClose={onClose}>
        <p>inside</p>
      </Sheet>,
    );
    const dialog = screen.getByRole("dialog");
    pointer(dialog, "pointerdown", { clientY: 100 });
    for (let y = 120; y <= 300; y += 20) pointer(dialog, "pointermove", { clientY: y });
    expect(dialog.style.getPropertyValue("--sheet-y")).toBe("200px");
    pointer(dialog, "pointerup", { clientY: 300 });
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
    expect(vibrate).toHaveBeenCalled();
    // @ts-expect-error cleanup
    delete navigator.vibrate;
  });

  it("a short drag springs back and does not close", async () => {
    const onClose = vi.fn();
    render(
      <Sheet title="filters" open onClose={onClose}>
        <p>inside</p>
      </Sheet>,
    );
    const dialog = screen.getByRole("dialog");
    pointer(dialog, "pointerdown", { clientY: 100 });
    pointer(dialog, "pointermove", { clientY: 130 });
    await new Promise((r) => setTimeout(r, 120)); // the finger came to rest, so it is not a flick
    pointer(dialog, "pointerup", { clientY: 130 });
    await new Promise((r) => setTimeout(r, 350));
    expect(onClose).not.toHaveBeenCalled();
    expect(dialog.style.getPropertyValue("--sheet-y")).toBe("0px");
  });

  it("escape closes it, and focus goes into the sheet and returns afterwards", async () => {
    const onClose = vi.fn();
    function Host() {
      const [open, setOpen] = useState(false);
      return (
        <>
          <button onClick={() => setOpen(true)}>open it</button>
          <Sheet
            title="filters"
            open={open}
            onClose={() => {
              onClose();
              setOpen(false);
            }}
          >
            <input aria-label="name" />
          </Sheet>
        </>
      );
    }
    render(<Host />);
    const opener = screen.getByText("open it");
    opener.focus();
    fireEvent.click(opener);
    const dialog = await screen.findByRole("dialog");
    expect(dialog.contains(document.activeElement)).toBe(true);
    fireEvent.keyDown(window, { key: "Escape" });
    await waitFor(() => expect(onClose).toHaveBeenCalled());
    await waitFor(() => expect(document.activeElement).toBe(opener));
  });
});

describe("pull to sync", () => {
  function Home({ onSync }: { onSync: () => void }) {
    const pull = usePullToSync(onSync);
    return (
      <div ref={pull.root} data-testid="home">
        <p>top</p>
      </div>
    );
  }

  it("a long pull from the top runs the sync once", async () => {
    const onSync = vi.fn();
    render(<Home onSync={onSync} />);
    const home = screen.getByTestId("home");
    const p = screen.getByText("top");
    fireEvent.touchStart(p, { touches: [{ clientY: 100 }] });
    for (let y = 120; y <= 400; y += 20) fireEvent.touchMove(p, { touches: [{ clientY: y }] });
    fireEvent.touchEnd(home);
    await waitFor(() => expect(onSync).toHaveBeenCalledTimes(1));
  });

  it("a short pull springs back without syncing", async () => {
    const onSync = vi.fn();
    render(<Home onSync={onSync} />);
    const home = screen.getByTestId("home");
    const p = screen.getByText("top");
    fireEvent.touchStart(p, { touches: [{ clientY: 100 }] });
    fireEvent.touchMove(p, { touches: [{ clientY: 140 }] });
    fireEvent.touchEnd(home);
    await new Promise((r) => setTimeout(r, 50));
    expect(onSync).not.toHaveBeenCalled();
  });
});
