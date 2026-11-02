# ADR-0021: the rebuild keeps the original visual and interaction design

- status: accepted
- date: 2026-11-02
- spec / architecture refs: docs/design-brief.md (superseded where it conflicts), docs/plan/README.md, the `main` app (src/, DESIGN.md)

## context
the rebuild was meant to change how sofar works, not how it looks or feels. the first rebuilt frontend replaced the design language (new tokens, a topbar and tab bar shell, a dark theme that followed the device) and dropped many interactions the owner had built deliberately and was fully happy with: swipe momentum and drag tints, haptics, pull to sync, draggable bottom sheets, rolling numbers, springy motion and page entrances. the owner wants the original design and interaction design back, with every behavior, route, api call and feature of the rebuilt app kept.

## decision
the rebuilt frontend keeps the original design: tokens (palette, dm sans, manrope and source sans 3, type scale, radii, shadows), the layout (left sidebar on desktop with the review count, bottom navigation on phones, home with the daily guide, review and goal tiles, an upcoming bills and accounts rail, this-month cards with progress bars), the components (cards, buttons, fields, chips, segmented controls, switches, pills, bottom sheets, toasts) and the interactions (global touch feedback with named haptic patterns and a ripple or sound fallback, swipe card with momentum, drag tints and cues, pull to sync, drag-to-dismiss sheets with focus trapping, rolling numbers, spring motion tokens, staggered page entrances, a settings switch for motion and touch feedback, reduced-motion handling).

- the original stylesheets are carried over unchanged into `web/src/design/` and loaded in their original order; `web/src/app/app.css` only gives the rebuilt screens' shared building blocks (page, card, stack, list, row, field, chip, bar, states) the same look.
- the original hooks are used as they were: `motion.ts`, `useSwipeCard.ts`, `useSheetDrag.ts`, `useSheetFocus.ts`, `usePullToSync.ts`, `RollingNumber.tsx`.
- screens with no old equivalent (money, owed, net worth, reports, alerts, access, your data and the rest) live under a tools page in the old style and use the same components and gestures.
- the old app had no dark mode. light is the default. dark and "follow my device" stay available in settings; the dark variant is derived from the old palette by inverting it and turning the hue back, and applies only when chosen.
- the fonts load from google fonts exactly as the old app did (the server's content security policy already allows fonts.googleapis.com and fonts.gstatic.com). this is the only third-party request the frontend makes; self-hosting the three families is the follow-up if that is not wanted.
- `docs/design-brief.md` is superseded wherever it conflicts with this; behavior is still defined by `docs/spec.md`.

## consequences
the app looks and feels like the one the owner liked, while the budget math, api usage and data flow stay exactly as rebuilt. the old css is a stack of overrides with fixed colors, so new screens should reuse the existing classes rather than add colors, and a real token layer (and a true dark palette) would be a larger cleanup that is deliberately not done here. a few tests wait for the swipe-out animation or the rolling number instead of asserting at once.

## alternatives considered
- keep the rebuilt design and tweak it: rejected, the owner asked for the original back.
- rewrite the old css onto new tokens: rejected for now, it risks visual drift for no behavior gain.
