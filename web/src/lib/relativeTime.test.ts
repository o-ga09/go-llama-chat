import { expect, it } from "vitest";
import { relativeTime } from "./relativeTime";

const now = new Date("2026-12-26T12:00:00Z");

it.each([
  ["2026-12-26T11:59:40Z", "たった今"],
  ["2026-12-26T12:00:05Z", "たった今"],
  ["2026-12-26T11:31:00Z", "29分前"],
  ["2026-12-25T21:00:00Z", "15時間前"],
  ["2026-12-24T11:00:00Z", "2日前"],
])("%s は %s", (iso, want) => {
  expect(relativeTime(iso, now)).toBe(want);
});
