# review and test guide

Everything the plan allows me to build is built. This is what is left for you, in the order that is quickest. Each step says what to do and what you should see. Anything that does not match is a bug: write down the screen and what you did.

## 0. get it running (5 minutes)

You need Go 1.26+, Node 24 and a Postgres you can create databases in (the `sofar-db` container is fine).

```bash
cd web && npm ci && npm run build && cd ..
export DATABASE_URL='postgres://USER:PASSWORD@127.0.0.1:5432/postgres?sslmode=disable'
go run ./cmd/sofar demo
```

It prints an address and a password. Open the address exactly as printed, sign in as `demo`, and look around. It is one simulated year in a throwaway database. It is read-only: anything that would change something answers "this is a demo, so nothing can be changed." The database is removed when you stop it with ctrl+c. It never touches your real data.

Because it is read-only, the demo shows every screen and every read. To try buttons that change things, use a real throwaway instance (step 5).

## 1. look at it on your phone (the M8 gate)

Open the demo from your phone (use `--addr 0.0.0.0:8090` and your machine's address) or the browser's phone view. Check each screen under "more":

| screen | what you should see |
|---|---|
| home | one big safe-to-spend number, about a day, the review prompt, "worth a look" |
| review | cards you can confirm, with the suggestion pre-selected and nothing confirmed for you |
| money, uncategorized, cover | the pot, goals, an overspend choice that never decides for you |
| search and bulk edit | the search words, a preview before any change, undo |
| grove | the picture, this week, quests, badges, last month's season |
| alerts, how the month went, reports | calm wording, lowercase, no exclamation points |
| net worth, debts, trips, tax, soft targets | numbers that come from the server, targets that say they are not limits |
| subscriptions, receipts, order history, import a file | previews before anything is saved |
| your data, access and security | exports, backup, restore, delete everything, tokens, webhooks, passkeys, sign-in history |
| home layout | turn cards on and off and reorder them; the home screen follows |

Things to judge by eye, which I cannot: spacing, thumb reach, anything too small to tap, anything that reads oddly, anything that feels like nagging.

## 2. the questions only you can answer

- **Amendments A-001 to A-010** in `docs/spec-amendments.md`: each has the evidence, my proposed change and the conservative behaviour I used meanwhile. Write "accepted", "rejected" or an alternative in the owner decision line. A-011 (no S3) and A-009 (the demo, built) are recorded as decided by you; change them if I read you wrong.
- **Defaults** in `docs/config-defaults.md`: anything that feels wrong for you is a setting, not a rule.
- **Vocabulary** in spec section 0a against what the screens say.

## 3. the live bank probe (M2.3)

This needs a **separate** SimpleFIN token from the one you will use in the app. Follow `docs/discovery/PROBE.md`. It is read-only and uses a handful of the day's requests. It tells me what your bank really returns (pending items, id rotation, depth of history), and whether holdings can be read from SimpleFIN, which I could not build until I see the real shape.

## 4. the importer dry run on your real data (M8)

Your existing data is untouched until you say so.

1. Take a `pg_dump` of the old database. Keep it.
2. `go run ./cmd/sofar import-legacy --dry-run`. Read the report: counts, anything it would skip and why.
3. Only when the report looks right: `--apply`. The old tables are quarantined in the `legacy` schema, never dropped.

## 5. try the buttons that change things

Use a scratch database, not your real one. Run `go run ./cmd/sofar serve` with `SOFAR_ENV=development`, `SOFAR_ORIGIN=http://127.0.0.1:8081` and `SOFAR_ADDR=127.0.0.1:8081`, create the login, then:

1. Import a CSV from your bank (import a file). Check the preview, the category mapping, apply, then undo.
2. Review a handful of transactions. Confirm one, change one, undo one.
3. Settings, access and security: make a token, add a webhook to a request-catcher on your network, add a passkey.
4. Your data: download a backup, delete everything, restore the backup. The numbers on home should be the same as before.
5. Turn the grove on, review for a few days, adjust the dial.

## 6. what I could not check

- Playwright specs (`web/e2e`) are written and unrun: they need `npx playwright install chromium`, which downloads a browser. Say yes and I will run them.
- Phone-width and tap-target quality beyond the screenshots I took.
- Real push notifications on an iPhone (needs HTTPS and the home screen install).
- SimpleFIN holdings and anything about your bank that the probe will show.

## 7. when you are done

Tell me which items failed or felt wrong. When the amendments are decided, the probe and importer pass and you are happy with the screens, the release checklist (`docs/plan/m12.md`, M12.7) can be signed off.
