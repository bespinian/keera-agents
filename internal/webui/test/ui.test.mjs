// Unit tests for the panel's pure helpers. node:test keeps the panel free of
// a build step and dependencies.

import { test } from "node:test";
import assert from "node:assert/strict";

import {
  money,
  francs,
  microsOf,
  until,
  splitList,
  plural,
  initials,
  every,
} from "../assets/ui.js";
import {
  firstLine,
  took,
  isLive,
  kindLabel,
  agentPath,
  taskPath,
  shellArg,
  sshHost,
  byteSize,
  callsTools,
} from "../assets/common.js";
import { modesFor } from "../assets/views/bindings.js";
import { setupText } from "../assets/views/connectors.js";
import { trimLog } from "../assets/views/logs.js";

test("money reads in francs with the currency first", () => {
  assert.equal(money(12_500_000), "CHF 12.50");
  assert.equal(money(0), "CHF 0.00");
  assert.equal(money(1_000_000), "CHF 1.00");
  // Small amounts keep their digits rather than rounding to zero.
  assert.equal(money(1234), "CHF 0.0012");
});

test("a budget field round-trips through micro-CHF", () => {
  assert.equal(francs(0), "");
  assert.equal(francs(50_000_000), "50");
  assert.equal(francs(12_500_000), "12.5");
  assert.equal(microsOf(""), 0);
  assert.equal(microsOf("50"), 50_000_000);
  assert.equal(microsOf("12.50"), 12_500_000);
  assert.equal(microsOf("12,5"), 12_500_000);
  assert.equal(microsOf("CHF 1'200"), 1_200_000_000);
  assert.equal(microsOf(francs(33_330_000)), 33_330_000);
  assert.ok(Number.isNaN(microsOf("-5")));
  assert.ok(Number.isNaN(microsOf("ten")));
});

test("until says how far ahead, and falls back to ago behind", () => {
  const now = Date.parse("2026-11-02T08:00:00Z");
  assert.equal(until("2026-11-02T08:00:20Z", now), "in a moment");
  assert.equal(until("2026-11-02T08:30:00Z", now), "in 30m");
  assert.equal(until("2026-11-02T11:00:00Z", now), "in 3h");
  assert.equal(until("2026-11-05T08:00:00Z", now), "in 3d");
  assert.equal(until("", now), "-");
  assert.match(until("2020-01-01T00:00:00Z", now), /ago|20/);
});

test("splitList reads a list typed by hand", () => {
  assert.deepEqual(splitList("a@x.ch, b@x.ch\n\nA@x.ch; c@x.ch"), [
    "a@x.ch",
    "b@x.ch",
    "c@x.ch",
  ]);
  assert.deepEqual(splitList("Anna@X.ch", { lower: true }), ["anna@x.ch"]);
  assert.deepEqual(splitList("finance, , urgent "), ["finance", "urgent"]);
  assert.deepEqual(splitList(""), []);
});

test("words and initials", () => {
  assert.equal(plural(1, "agent"), "agent");
  assert.equal(plural(3, "agent"), "agents");
  assert.equal(initials("Anna Muster", "anna@x.ch"), "AM");
  assert.equal(initials("", "anna@x.ch"), "AN");
});

test("firstLine turns a prompt into a title", () => {
  assert.equal(
    firstLine("\n  Summarise the tickets\nand more"),
    "Summarise the tickets",
  );
  assert.equal(firstLine("x".repeat(100), 10), "xxxxxxxxx…");
  assert.equal(firstLine(""), "");
});

test("took measures a task, or how long it has run", () => {
  const t = {
    started_at: "2026-11-02T08:00:00Z",
    finished_at: "2026-11-02T08:01:30Z",
  };
  assert.equal(took(t), "1 min 30 s");
  assert.equal(
    took(
      { started_at: "2026-11-02T08:00:00Z" },
      Date.parse("2026-11-02T08:00:45Z"),
    ),
    "45 s",
  );
  assert.equal(took({}), "");
  assert.ok(isLive("queued") && isLive("running") && !isLive("failed"));
});

test("a binding offers the modes its kind supports", () => {
  assert.deepEqual(modesFor({ chat: true, files: false }), ["chat"]);
  assert.deepEqual(modesFor({ chat: false, files: true }), ["watch", "files"]);
  assert.deepEqual(modesFor({ code: true }), ["repo"]);
  assert.deepEqual(modesFor({ api: true }), ["read", "write"]);
  assert.deepEqual(modesFor({ api: true, inbox: true }), ["read", "write", "inbox"]);
  assert.deepEqual(modesFor({ api: true, inbox: true }, true), ["read", "write"]);
  assert.deepEqual(modesFor({ app: true }), ["chat"]);
  assert.deepEqual(modesFor(null), []);
  // A workspace takes no tasks, so it neither answers chats nor watches.
  assert.deepEqual(modesFor({ app: true }, true), []);
  assert.deepEqual(modesFor({ chat: true, files: true, code: true }, true), [
    "files",
    "repo",
  ]);
  assert.equal(kindLabel("slack", []), "slack");
  assert.equal(
    kindLabel("teams", [{ kind: "teams", label: "Teams" }]),
    "Teams",
  );
});

test("set-up text names the webhook before it exists", () => {
  assert.equal(
    setupText("Paste {webhook} in the app.", true),
    "Paste the webhook URL above in the app.",
  );
  assert.match(
    setupText("Paste {webhook} in the app.", false),
    /shown once saved/,
  );
  assert.equal(
    setupText(
      "Add the redirect URI {callback}.",
      false,
      "https://k/auth/connector/callback",
    ),
    "Add the redirect URI `https://k/auth/connector/callback`.",
  );
});

test("the log pane keeps the newest lines", () => {
  assert.equal(trimLog("short", 100), "short");
  assert.equal(trimLog("one\ntwo\nthree\n", 8), "three\n");
});

test("paths encode the id, so it stays one segment", () => {
  assert.equal(agentPath("agent_1"), "/agents/agent_1");
  assert.equal(agentPath("a/b?c"), "/agents/a%2Fb%3Fc");
  assert.equal(agentPath("agent_1", "tasks"), "/agents/agent_1/tasks");
  assert.equal(taskPath("t 1"), "/tasks/t%201");
});

test("every skips hidden tabs and busy runs, and stops with the screen", async (t) => {
  t.mock.timers.enable({ apis: ["setInterval"] });
  globalThis.document = { hidden: false };
  const teardowns = [];
  const ctx = { onTeardown: (fn) => teardowns.push(fn) };
  const settle = () => new Promise((r) => setImmediate(r));

  let runs = 0;
  let finish;
  every(ctx, 1000, () => {
    runs++;
    return new Promise((r) => (finish = r));
  });

  t.mock.timers.tick(1000);
  assert.equal(runs, 1);
  // Still running: the next tick waits.
  t.mock.timers.tick(1000);
  assert.equal(runs, 1);
  finish();
  await settle();

  document.hidden = true;
  t.mock.timers.tick(1000);
  assert.equal(runs, 1);
  document.hidden = false;
  t.mock.timers.tick(1000);
  assert.equal(runs, 2);
  finish();
  await settle();

  for (const fn of teardowns) fn();
  t.mock.timers.tick(5000);
  assert.equal(runs, 2);
});

test("every stops when told to", async (t) => {
  t.mock.timers.enable({ apis: ["setInterval"] });
  globalThis.document = { hidden: false };
  let runs = 0;
  const stop = every({ onTeardown() {} }, 1000, () => {
    runs++;
    stop();
  });
  t.mock.timers.tick(3000);
  assert.equal(runs, 1);
});

test("byteSize reads sizes as people write them", () => {
  for (const [typed, want] of [
    ["4 GB", "4Gi"],
    ["4gb", "4Gi"],
    ["512 MB", "512Mi"],
    ["1.5 GB", "1.5Gi"],
    ["4G", "4Gi"],
    ["64 KB", "64Ki"],
    ["4Gi", "4Gi"],
    ["2", "2"],
    ["500m", "500m"],
    ["", ""],
    ["lots", "lots"],
  ]) {
    assert.equal(byteSize(typed), want, typed);
  }
});

test("sshHost is the name, or the id when ssh would refuse the name", () => {
  assert.equal(sshHost({ id: "wks_1", name: "api" }), "api");
  assert.equal(sshHost({ id: "wks_1", name: "my-ws_2.0" }), "my-ws_2.0");
  assert.equal(sshHost({ id: "wks_1", name: "My VS Code" }), "wks_1");
  assert.equal(sshHost({ id: "wks_1", name: "-x" }), "wks_1");
});

test("shellArg keeps a name with spaces one argument", () => {
  assert.equal(shellArg("api"), "api");
  assert.equal(shellArg("my-ws_2.0"), "my-ws_2.0");
  assert.equal(shellArg("my space"), "'my space'");
  assert.equal(shellArg("it's"), `'it'\\''s'`);
  assert.equal(shellArg(""), "''");
  assert.equal(shellArg("$(rm -rf)"), "'$(rm -rf)'");
});

test("callsTools trusts a gateway too old to list capabilities", () => {
  assert.equal(
    callsTools({ alias: "a", capabilities: ["tools", "vision"] }),
    true,
  );
  assert.equal(callsTools({ alias: "a", capabilities: ["vision"] }), false);
  assert.equal(callsTools({ alias: "a", capabilities: [] }), false);
  assert.equal(callsTools({ alias: "a", capabilities: null }), true);
  assert.equal(callsTools({ alias: "a" }), true);
});
