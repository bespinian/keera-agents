// One workspace: its state and controls, how to reach it, its settings, its
// connectors and what it printed.

import { api } from "../api.js";
import {
  h,
  fact,
  icon,
  icons,
  listHead,
  gone,
  confirm,
  toast,
  card,
  every,
  date,
  money,
  avatarOf,
  modal,
  stat,
  num,
  plural,
  ago,
  dateTime,
  dash,
  currentRange,
  rangeOf,
  rangePicker,
} from "../ui.js";
import { areaChart, axisMoney } from "../chart.js";
import {
  agentStatePill,
  isUp,
  workspacePath,
  detailTabs,
  settingsCard,
  machineText,
  EXPERIENCES,
  stateNote,
  workspaceState,
  gatewayModelLink,
  gatewayKeyLink,
  ownerLink,
  machineButtons,
} from "../common.js";
import { noRuntime } from "./agents.js";
import { bindingsTab } from "./bindings.js";
import { skillsTab } from "./skills.js";
import { logPane } from "./logs.js";
import { workspaceForm, connectSteps } from "./workspaces.js";
import { agentCostCard } from "./billing.js";

export async function workspaceView(ctx) {
  let w;
  try {
    w = await api.workspace(ctx.param);
  } catch (err) {
    if (err.status === 404) {
      return gone(ctx, "/workspaces", "Workspaces", "No such workspace", "It was deleted, or it is not yours.");
    }
    throw err;
  }
  const state = workspaceState(w);
  ctx.setTitle(
    w.name,
    w.description || "",
    avatarOf(w.name, { agent: true, glyph: EXPERIENCES[w.experience]?.icon || icons.workspace, large: true }),
    // Running is the usual state, so only another one is pointed out.
    state !== "running" ? agentStatePill(state, w.state_detail) : null,
  );

  if (w.state === "starting") {
    every(ctx, 4000, async () => {
      const fresh = await api.workspace(w.id);
      if (fresh.state !== "starting") ctx.reload();
    });
  }

  const { strip, panel } = detailTabs(
    ctx,
    [
      {
        value: "overview",
        label: "Overview",
        view: overviewTab,
        tools: (ctx) => rangePicker(ctx, currentRange()),
      },
      { value: "settings", label: "Settings", view: settingsTab },
      { value: "skills", label: "Skills", count: (w.skills || []).length, view: skillsTab },
      { value: "connectors", label: "Connectors", count: (w.bindings || []).length, view: bindingsTab },
      { value: "logs", label: "Logs", view: logPane },
    ],
    (tab) => workspacePath(w.id, tab),
    w,
  );

  return h("div", { class: "grid" }, head(ctx, w, state), noRuntime(ctx.state.me), strip, panel);
}

function head(ctx, w, state) {
  const act = (action, done) => async () => {
    await api.workspaceAction(w.id, action);
    toast(`${w.name} ${done}`, "good");
    ctx.reload();
  };
  // Only its owner and administrators can load a workspace, so whoever sees
  // it may change it.
  const control = machineButtons(w.enabled !== false && isUp(w.state), act, "Your files are kept.");
  // Connecting wakes a suspended workspace, but not a stopped one. Only its
  // owner gets in.
  const awake = w.enabled !== false && (isUp(w.state) || w.state === "suspended");
  const connect =
    awake && w.can_connect
      ? h(
          "button",
          {
            class: "btn",
            title: "How to get into it",
            onClick: () =>
              modal({
                title: `Connect to ${w.name}`,
                subtitle: "With the keera CLI",
                body: connectSteps(w),
                wide: true,
              }),
          },
          icon(icons.terminal),
          "Connect",
        )
      : null;
  // On a wide screen the controls move to the topbar; why a machine failed
  // stays here.
  return listHead(stateNote(state, w.state_detail), [control, connect]);
}

async function overviewTab(ctx, w) {
  const since = currentRange();
  const period = rangeOf(since).long.toLowerCase();
  // Whoever sees a workspace may see what its machine costs.
  const [act, cost] = await Promise.all([
    api.workspaceActivity(w.id, since),
    ctx.state.me.billing ? api.workspaceCost(w.id).catch(() => null) : null,
  ]);
  const keyLink = gatewayKeyLink(ctx, w);
  // Machine time is only metered while billing is on.
  const billed = act.billing;
  // areaChart leaves heading, the card's, alone.
  const chart = billed
    ? {
        heading: "Cost",
        title: "Machine cost over time",
        key: "cost_micros",
        value: money,
        axis: axisMoney,
        none: "Nothing spent in this period",
      }
    : {
        heading: "Connections",
        title: "Connections over time",
        key: "connections",
        value: (n) => `${num(n)} ${plural(n, "connection")}`,
        none: "No connections in this period",
      };
  const facts = card(
    "This workspace",
    [
      // In the same order as an agent's.
      fact("Owner", ownerLink(ctx, w)),
      // The coding agent can switch to any model its key may use.
      fact("Model", [gatewayModelLink(ctx, w.model), h("span", { class: "muted" }, " to start with")]),
      keyLink ? fact("API key", keyLink) : null,
      fact("Experience", EXPERIENCES[w.experience]?.what || w.experience),
      fact("Budget", w.budget_micros ? `${money(w.budget_micros)} a month` : "None of its own"),
      fact("Machine", machineText(w.class)),
      fact("Created", date(w.created_at)),
      h(
        "div",
        { class: "hint" },
        "A workspace nobody is connected to goes to sleep after a while. It wakes when you connect.",
      ),
    ],
    { bodyClass: "card-body facts" },
  );
  return h(
    "div",
    { class: "grid" },
    h(
      "div",
      { class: billed ? "grid grid-4" : "grid grid-2" },
      billed ? stat("Machine cost", money(act.cost_micros), period) : null,
      billed ? stat("Running", `${num(act.running_hours)} ${plural(act.running_hours, "hour")}`, period) : null,
      stat("Connections", num(act.connections), period),
      stat(
        "Last active",
        w.last_active_at ? ago(w.last_active_at) : dash(),
        w.last_active_at ? dateTime(w.last_active_at) : "not yet",
      ),
    ),
    card(chart.heading, areaChart(act.series, { bucket: act.bucket, ...chart })),
    h("div", { class: "grid grid-2" }, facts, cost ? agentCostCard(ctx, cost) : null),
  );
}

async function settingsTab(ctx, w) {
  const form = await workspaceForm(ctx, w);
  const settings = settingsCard(
    ctx,
    form.el,
    async () => {
      await api.updateWorkspace(w.id, form.values());
      return "Changes saved";
    },
    form.cost,
  );
  // A form as wide as the screen is hard to read down.
  return h(
    "div",
    { class: "grid", style: { maxWidth: "820px" } },
    settings,
    h(
      "div",
      { class: "card" },
      h(
        "div",
        { class: "card-body row", style: { flexWrap: "wrap" } },
        h(
          "div",
          { class: "stack", style: { flex: "1 1 280px" } },
          h("strong", {}, "Delete this workspace"),
          h("span", { class: "muted small" }, "Stops its machine, deletes its files, and revokes its key."),
        ),
        h(
          "button",
          {
            class: "btn btn-danger",
            onClick: () =>
              confirm({
                title: `Delete ${w.name}?`,
                body: "Its machine and every file in it are deleted, and its key is revoked. This cannot be undone.",
                confirmLabel: "Delete workspace",
                danger: true,
                onConfirm: () => api.deleteWorkspace(w.id),
                done: () => {
                  ctx.navigate("/workspaces");
                  return `${w.name} deleted`;
                },
              }),
          },
          "Delete workspace",
        ),
      ),
    ),
  );
}
