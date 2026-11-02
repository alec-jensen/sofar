# config defaults

Every tunable default lives here and is exposed in settings. Add a row whenever the spec or an implementation decision introduces a default.

| setting | default | spec ref | notes |
|---|---|---|---|
| scheduled sync times | about 06:00 and 18:00 home time | S15 | two pulls per day |
| manual sync cooldown / daily cap | 1 hour / about 6 per day | S15 | stays well under the provider cap |
| stale data threshold | 48 hours | S10, S15 | |
| recurrence detection threshold | 3 occurrences | S14 | |
| missing occurrence grace | 25% of interval, capped at 3 days | S14 | |
| boundary attribution tolerance | min(5 days, interval/4) | S3 | |
| unmatched reimbursement hold | 30 days | S12 | |
| held-payment grace window | 5 days | S12a | learned per account over time |
| pot default destination | general savings, at month end | S2 | |
| emergency fund target | 3 months of spending | S8 | trailing 3-month actual bills plus spending |
| emergency fund rebuild suggestion | 6 months | S8 | chosen at withdrawal time |
| merchant rule induction | 2 consistent labels | S18a | |
| conditional rule induction | 3 consistent labels | S18a | |
| learned rule probation | 5 matches | S18a | |
| reimbursement pattern graduation | 3 consecutive confirmations, no rejections | S12b | |
| materiality gate (no auto-tentative above) | $100 | S12b | |
| auto-tentative precision target | 99% | S12b | release gate |
| teach-once accuracy target | 95% | S18a | release gate |
| first-pass accuracy targets | 90% by day 30, 95% by day 90 | S18a | release gate |
| audit mode | off | S18a | |
| AI assistant | off, aggregates only | S19.17 | |
| session length | 30 days sliding | S19.19 | `last_seen_at` is written at most once an hour per session |
| recovery codes | 8, one use each | S19.19 | shown once, stored bcrypt-hashed; replaced on regeneration |
| login attempts | 10 per address per 15 minutes | S19.19 | a success clears them; after 20 failures overall, failures are delayed up to 3 s |
| job retry backoff | 30 s doubling, capped at 6 h | A7 | |
| idempotency key retention | until purged | A6 | a purge job comes later |
| gamification level | full | S19.25 | off, quiet, full |
| celebration intensity | 2 | S19.25 | 0 to 3 |
| celebration taper | on | S19.25 | quieter over time |
| tended day threshold | queue cleared or 5 deliberate decisions | S19.25 | days with nothing new count as tended |
| tended week threshold | 4 tended days | S19.25 | |
| freeze accrual | 1 per 4 tended weeks, max 3 | S19.25 | earned, never bought |
| streak decay on a missed week | minus 25%, rounded down | S19.25 | longest streak preserved |
| quick confirm dwell threshold | 1.5 seconds | S19.25 | below this earns 0 growth |
| growth soft daily cap | 60 (50% value after 40) | S19.25 | |
| growth level thresholds | 0, 100, 300, 700, 1500, 3000, 6000, 12000, 24000, 48000 | S19.25 | |
| clean-books hidden-share limit | unusual share withholds the award | S19.25 | threshold tunable |
| gamification notifications | off | S19.25 | optional weekly recap |
| transfer pairing window | 3 days (5 for an account pair paired 3 or more times) | S12 | transaction dates |
| transfer ask delay | 3 days | S12 | a lone transfer-looking row waits this long for a partner |
| match suggestion threshold | 0.6 calibrated probability | S12a | raised by the hidden-pending hint, never lowered |
| match ambiguity margin | 0.15 | S12a, S12b | best must beat the runner-up by this much or it asks |
| match auto-tentative confidence | 0.8 | S12b | only for a proven pattern |
| held payment grace | 5 days from the payment | S12a | then asks "what was it for"; later learned per account |
| held payment hold | 30 days after the grace | S12 | held outside income, then needs a decision |
| match lookback | 30 days (payer's own lag plus 2 once learned) | S12b | |
| posting delay | 3 days (the account's median once measured) | S12a | not penalized for an expense dated after the payment |
| materiality gate | $100 | S12b | above this a link is never auto-tentative |
| pattern graduation | 3 consecutive confirmations, no strike | S12b | one strike or rejection returns it to suggest-only |
| pattern share tolerance | 4 points, widened to twice the payer's own spread, at most 10 | S12b | tips and rounding |
| pattern precision floor | 80% over the last 10, at least 5 | S12b | below this the pattern is demoted and the owner told |
| pattern decay | 120 days without a confirmation | S12b | demoted to suggest-only |
| receivable aging alerts | 14, 30 and 60 days (the payer's own lag when known) | S12a | |
| receivable overdue | past the expected-by date, else 30 days | S12a | derived, never stored |
| matching job | after every import or manual entry, and nightly at 03:45 home time | A7 | keyed per minute and per day |
| alert quiet hours | 22:00 to 08:00 home time | S19.3 | holds every push channel, critical included |
| non-critical push limit | 1 per 24 hours | S19.3 | the rest wait and ride with the next |
| alerts on by default | auth failure, sync paused, overspend, projected shortfall, daily review reminder | S19.3 | all others off until the owner turns them on |
| low balance | $50 per budget account | S19.3 | threshold per alert, editable |
| large transaction | $500 or 3 times that merchant's median | S19.3 | |
| unusual amount | 2.5 times that merchant's median, at least 3 earlier charges | S19.3 | |
| stale data | 48 hours without a good sync | S19.3 | |
| card utilization | 70% of the limit | S19.3 | |
| insight weekly digest | Sunday from 17:00, once per ISO week | S19.3 | outside quiet hours |
| insight thresholds | category 30% and $20 over the two-month average; pace 20% and $50; concentration 30% | S19.3 | |
| receipt file retention | 730 days (0 keeps forever) | S19.6 | drops the file only, only for matched receipts; what was read stays |
| receipt file size | 10 MB, jpeg png webp heic pdf | S19.6 | judged by the file's bytes |
| receipt match window | exact amount, date within 5 days, merchant must read the same | S19.6 | two candidates under 2 days apart are offered, not suggested |
| learned split suggestion | 2 earlier splits into the same categories, shares within 5 points | S19.6 | shown, never applied |
| learned tag suggestion | 3 earlier transactions at the merchant, at least 70% carry it | S19.6 | |
| order itemization | charge within 14 days after the order, exact sum, up to 16 orders | S19.6 | ambiguous sums ask |
| OCR sidecar | off | S19.6 | owner sets the address; private addresses need an explicit allow |
| price increase memory | 3% or more and held for two charges (or the latest charge) | S19.10 | |
| trial detection | first-ever charge up to $5, last 40 days, at a service-like merchant; conversion suggested 30 days out | S19.10 | suggestion only |
| cancellation grace | a charge more than 3 days after cancelling counts as a charge; 62 quiet days verify | S19.10 | |
| renewal calendar | next 60 days | S19.10 | |
| growth diminishing returns | the same action: full for 5, half to 15, a quarter after | S19.25 | per day |
| growth hard daily cap | 60 | S19.25 | half value from 40 |
| tended week | 4 tended days (1 to 7) | S19.25 | weeks run Monday to Sunday in home time |
| freezes | 1 per 4 tended weeks, at most 3 | S19.25 | stop accruing at the cap |
| streak decay | a quiet week without a freeze removes a quarter, rounded down | S19.25 | the longest is kept |
| clean books hidden share | withheld above 15% of the month hidden | S19.25 | silently |
| quests per week | 3 | S19.25 | |
| fluency tiers | learning below 70, getting 70, good 85, fluent 90, native 95 (at least 20 suggested labels in 30 days) | S19.25 | |
| celebration intensity | 2 (0 to 3), taper on | S19.25 | 0 or reduced motion means no animation |
| home currency | USD | S19.14 | the plan is computed in it |
| exchange rate source | Frankfurter, daily cache | S19.14 | pluggable; a weekend or holiday uses the last rate known |
| holdings disagree | more than 2% from the balance, or balance zero with holdings | S19.13 | flagged, never summed |
| pending drop period | 14 days (1 to 60) | S19.24 | then dropped from the strip with a note |
| tax set-aside | 0% (off) | S19.22 | percent of last month's self-employment income |
| soft target alert | 90% (1 to 200) | S19.23 | informational |
| trip auto-tag margin | the trip's dates, plus destination matches within 7 days | S19.21 | previewed, applied as one undoable bulk tag |
| api token rate limit | 120 requests a minute per token (changeable per token) | S19.18 | 429 with a retry-after |
| step-up window | 5 minutes after confirming the password | S19.19 | export, backup, restore, wipe, token, passkey and SSO changes |
| webhook retries | 1m, 5m, 30m, 2h, 12h, then failed (6 attempts), replayable by hand | S19.18 | |
| assistant | off; aggregates only; no external calls | S19.17 | the owner supplies the model endpoint and widens the scope |
| scheduled backup | off; daily at 03:30 home time; keep 7 | S17 | a folder or a webdav share; a weekly plan runs Sundays; the passphrase and the webdav password are sealed |
| backup passphrase | at least 8 characters | S17 | argon2id (3 passes, 64 MiB) then AES-256-GCM |
| receipt file encryption | off (SOFAR_ENCRYPT_FILES=true to turn on) | S19.19 | new files only; plain files still read; needs SOFAR_ENCRYPTION_KEY kept safe |
| wipe confirmation | the typed phrase "wipe everything" plus a fresh password confirmation | S17 | the only action that asks before deleting |
| imported category suggestion | confidence 0.85, source "import" | S19.5 | a suggestion only; the row still waits for review |
| performance: hero screen | under 200 ms on the server, measured at 6 ms with ten years and 232 thousand transactions | A9.8 | a tunable expectation, not a spec rule |
| performance: recompute of a changed old month | under 3 s at 232 thousand transactions (about 1 s at 55 thousand) | A9.8 | the plan said 2 s; the history is read afresh after any change, which is most of the time |
| performance: rule backtest over full history | under 10 s, measured 3.8 s at 232 thousand | A9.8 | |
| performance: full recompute of every month | about 3.4 s at 232 thousand | A9.8 | `sofar recompute --all` |
| performance: matcher on hundreds of open items | under 1 s | A9.8 | covered by the matching suites |
| history cache | kept until any table behind the numbers changes (`data_version`) or the home day changes | A9.8 | in memory, one copy |
| scheduled checks | weekly: the ten-year performance check, govulncheck and npm audit | A9.8, A9.9 | CI |
| confidence ceiling, merchant with no label of yours | 0.5 (model and case memory only) | S18a | `newMerchantCap` in `internal/categorize/suggest.go` |
| confidence ceiling, merchant that sells across categories | 0.6 (model, case memory and built-in seed rules; rules you wrote or confirmed are not capped) | S18a | `ambiguousCap` |
| model calibration | Platt scaling fitted at each retrain from 4-fold held-out predictions; identity under 48 labels | S18a | `outOfFoldCalibrator` |
