// Every string the grove shows on the client lives here, so one lint covers them (S19.25 copy rules).
// Lowercase, warm, calm. No exclamation points, no guilt. Never failed, lost, broken, missed or behind.
export const PLAY = {
  title: "grove",
  caughtUp: "all caught up. something grew.",
  earned: "earned",
  skip: "skip",
  backfillTitle: "what you did before",
  backfillBody: "you had already done some things before the grove started. you can add badges for them, once. it adds badges only, never growth.",
  backfillGo: "add those badges",
  backfillDone: "added",
  off: "the grove is off. turn it on in settings whenever you like.",
  level: "level",
  week: "this week",
  quests: "this week's quests",
  noQuests: "nothing to suggest this week. the books look good.",
  awards: "badges",
  noAwards: "nothing earned yet. they arrive on their own.",
  fluency: "how well sofar knows you",
  season: "last month's season",
  seasonShare: "save as an image",
  ownChallenge: "add your own challenge",
  ownChallengeHint: "your own goals are always welcome here",
  done: "done",
  dial: "the grove",
  dialOff: "off: nothing is tracked",
  dialQuiet: "quiet: weeks, badges and text only",
  dialFull: "full: the grove, growth, quests and badges",
  intensity: "celebration size",
  taper: "celebrate a little less over time",
  notifications: "a weekly note about your grove",
  rest: "rest until",
  restHint: "resting pauses your weeks and costs nothing",
  reset: "reset the grove",
  resetHint: "this deletes everything the grove has grown. your budget is not touched.",
  resetConfirm: "yes, reset it",
} as const;

export const FORBIDDEN = ["failed", "lost", "broken", "missed", "behind"];

/** The same rules as the server lint: forbidden words, exclamation points, an uppercase start. */
export function lint(s: string): string[] {
  const out: string[] = [];
  const low = s.toLowerCase();
  for (const w of FORBIDDEN) if (new RegExp(`\\b${w}\\b`).test(low)) out.push(`forbidden word ${w}`);
  if (s.includes("!")) out.push("exclamation point");
  const first = s.match(/[A-Za-z]/);
  if (first && first[0] !== first[0].toLowerCase()) out.push("starts uppercase");
  return out;
}
