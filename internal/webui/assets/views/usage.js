// The usage report: the organisation's tasks and what its machines cost,
// grouped by project, agent, user or day, as Usage in Keera Gateway. Model
// calls are there, under each agent's key.

import { api } from "../api.js";
import {
  h,
  table,
  num,
  money,
  amount,
  plural,
  rangePicker,
  remembered,
  remember,
  RANGES as SHARED_RANGES,
  listHead,
  card,
} from "../ui.js";
import { lineChart, axisMoney } from "../chart.js";
import { agentPath, workspacePath, gatewayLink } from "../common.js";

// The table's columns that the chart's views sort by, and the name the first
// column's sort is kept under.
const TASKS = "Tasks";
const COST = "Machine cost (CHF)";
const NAME = "name";

const GROUPS = [
  { key: "project", label: "Project" },
  { key: "agent", label: "Agent" },
  { key: "user", label: "User" },
  { key: "day", label: "Day" },
];

const MEASURES = [
  { key: "tasks", label: "Tasks" },
  { key: "cost", label: "Cost" },
];

const PALETTE = [1, 2, 3, 4, 5].map((i) => `var(--s${i})`);

// The shared windows plus a quarter, as on Keera Gateway. Kept apart from
// the shared choice, so a quarter does not carry over to the dashboard.
const RANGES = [...SHARED_RANGES, { label: "90d", since: "2160h", long: "Last 90 days" }];

export async function usageView(ctx) {
  const stored = remembered("keera.usage.group");
  const groupBy = GROUPS.some((g) => g.key === stored) ? stored : "project";
  const range = remembered("keera.usage.range");
  const since = RANGES.some((r) => r.since === range) ? range : "720h";

  const res = await api.usage(groupBy, since);
  const rows = res.data || [];
  const billed = Boolean(res.billing);
  const tasks = rows.reduce((a, r) => a + r.tasks, 0);
  const total = rows.reduce((a, r) => a + r.cost_micros, 0);
  ctx.setSubtitle(`${num(tasks)} ${plural(tasks, "task")}` + (billed ? ` · ${money(total)}` : ""));

  const head = listHead(null, [
    gatewayLink(ctx, "/usage", "Model calls", "What agents' model calls cost, in Keera Gateway"),
    rangePicker(ctx, since, { ranges: RANGES, key: "keera.usage.range" }),
  ]);

  // The grouping changes the report, not the screen, so it stays above the
  // chart.
  const controls = h(
    "div",
    { class: "row", style: { marginBottom: "16px" } },
    h(
      "div",
      { class: "seg" },
      GROUPS.map((g) =>
        h(
          "button",
          {
            type: "button",
            "aria-pressed": String(g.key === groupBy),
            onClick: () => {
              if (g.key === groupBy) return;
              remember("keera.usage.group", g.key);
              ctx.reload();
            },
          },
          g.label,
        ),
      ),
    ),
  );

  const names = new Map(rows.map((r) => [r.group, r.name]));
  const lineName = (l, cost) => {
    if (l.other) return "Other";
    if (groupBy === "day") return cost ? "Machine cost" : "Tasks";
    return names.get(l.group) || l.group;
  };
  const chartData = res.chart || {};
  const taskLines = chartData.lines || [];
  const costLines = chartData.cost_lines || [];
  // A group keeps its colour in both views. One that leads only by cost
  // takes a colour no other cost line has.
  const colours = new Map(taskLines.filter((l) => !l.other).map((l, i) => [l.group, PALETTE[i]]));
  const free = PALETTE.filter((c) => !costLines.some((l) => colours.get(l.group) === c));
  for (const l of costLines) {
    if (!l.other && !colours.has(l.group)) colours.set(l.group, free.shift());
  }

  const chartCard = (measure) => {
    const cost = measure === "cost";
    // Without billing there is no cost to show.
    const picker = billed
      ? h(
          "div",
          { class: "seg" },
          MEASURES.map((m) =>
            h(
              "button",
              {
                type: "button",
                "aria-pressed": String(m.key === measure),
                onClick: () => {
                  if (m.key === measure) return;
                  remember("keera.usage.chart", m.key);
                  // Both are in the report already, so only the chart changes.
                  shown.replaceWith((shown = chartCard(m.key)));
                  // The table follows, so its top rows are the chart's lines.
                  // Days stay in date order, a timeline.
                  if (groupBy === "day") return;
                  const by = m.key === "cost" ? COST : TASKS;
                  keepSort(by, "desc");
                  body.sortBy?.(by, "desc");
                },
              },
              m.label,
            ),
          ),
        )
      : null;
    return card(
      cost ? "Machine cost (CHF)" : "Tasks",
      lineChart(
        chartData.at,
        (cost ? costLines : taskLines).map((l) => ({
          label: lineName(l, cost),
          color: l.other ? "var(--faint)" : colours.get(l.group),
          dashed: l.other,
          counts: l.counts,
        })),
        cost
          ? {
              bucket: chartData.bucket,
              value: money,
              axis: axisMoney,
              title: "Machine cost over time",
              none: "Nothing spent in this period",
            }
          : { bucket: chartData.bucket },
      ),
      { tools: picker, style: { marginBottom: "16px" } },
    );
  };
  const chosen = billed && remembered("keera.usage.chart") === "cost" ? "cost" : "tasks";
  let shown = chartCard(chosen);

  // The sort carries over to every grouping. The first column is named after
  // the grouping, so it is kept as NAME. Without a choice, the table sorts as
  // the chart does.
  const groupLabel = GROUPS.find((g) => g.key === groupBy).label;
  const columnOf = (label) => (label === NAME ? groupLabel : label);
  const keepSort = (label, dir) => remember("keera.usage.sort", `${label === groupLabel ? NAME : label}:${dir}`);
  const [keptBy, keptDir] = (remembered("keera.usage.sort") || "").split(":");
  // A kept cost sort means nothing without billing.
  const kept = keptBy && (billed || keptBy !== COST) ? keptBy : null;
  const sortBy = kept ? columnOf(kept) : chosen === "cost" ? COST : TASKS;
  const sortDir = kept ? keptDir : "desc";

  // Faint: deleted since, or no project.
  const label = (r) =>
    h(
      "div",
      { class: "stack" },
      h("span", { class: r.deleted || !r.group ? "faint" : "" }, r.deleted ? `${r.name} (deleted)` : r.name),
      r.note ? h("span", { class: "faint", style: { fontSize: "11px" } }, r.note) : null,
    );
  const columns = [
    // So the first column does not jump when the grouping changes.
    { label: groupLabel, width: "40%", cell: label, sortKey: (r) => r.name.toLowerCase() },
    { label: TASKS, num: true, cell: (r) => num(r.tasks), sortKey: (r) => r.tasks, sortDir: "desc" },
    {
      label: "Failed",
      num: true,
      cell: (r) =>
        r.failed ? h("span", { style: { color: "var(--bad)" } }, num(r.failed)) : h("span", { class: "faint" }, "0"),
      sortKey: (r) => r.failed,
      sortDir: "desc",
    },
  ];
  if (billed) {
    columns.push({
      label: COST,
      num: true,
      cell: (r) => h("strong", {}, amount(r.cost_micros)),
      sortKey: (r) => r.cost_micros,
      sortDir: "desc",
    });
  }
  // A live agent or workspace opens; a deleted one has no page.
  const open = (r) => {
    if (groupBy !== "agent" || r.deleted) return null;
    return r.kind === "workspace" ? workspacePath(r.group) : agentPath(r.group);
  };
  const body = table(columns, rows, {
    ctx,
    open,
    // Days open in date order, a timeline.
    sortBy: groupBy === "day" ? groupLabel : sortBy,
    sortDir: groupBy === "day" ? "asc" : sortDir,
    onSort: keepSort,
    search: groupBy === "day" ? null : (r) => `${r.name} ${r.note || ""}`,
    searchLabel: groupLabel.toLowerCase() + "s",
    emptyTitle: "Nothing in this period",
    emptyBody: billed
      ? "Tasks show here once agents get them, and machine cost once a machine runs."
      : "Tasks show here once agents get them.",
  });

  const foot = rows.length
    ? h(
        "div",
        { class: "card", style: { marginTop: "12px" } },
        h(
          "div",
          { class: "card-body row" },
          h("strong", {}, "Total"),
          h("div", { class: "spacer" }),
          h("span", { class: "muted" }, `${num(tasks)} ${plural(tasks, "task")}`),
          billed ? h("strong", {}, money(total)) : null,
        ),
      )
    : null;

  const note = h(
    "div",
    { class: "hint", style: { marginTop: "14px" } },
    "An agent's or workspace's tasks and machine count under its project and owner as they are now. " +
      "Model calls are in Keera Gateway, under each agent's key.",
  );

  return h("div", {}, head, controls, shown, body, foot, note);
}
