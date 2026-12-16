// One agent: its state and controls, and a tab each for what it is, what it
// did, where it takes work, what it may use, what it printed and how it is
// set up.

import { api } from "../api.js";
import {
  h,
  pill,
  stat,
  num,
  ago,
  stamp,
  dash,
  date,
  dateTime,
  money,
  fact,
  icon,
  icons,
  listHead,
  gone,
  confirm,
  link,
  card,
  actionCard,
  listCard,
  miniRow,
  isAdmin,
  plural,
  avatarOf,
  agentIconPath,
  currentRange,
  rangeOf,
  rangePicker,
  kindMark,
  brandMark,
} from "../ui.js";
import {
  agentStatePill,
  ACCESS,
  taskStatePill,
  firstLine,
  sourceCell,
  tasksCard,
  taskTotal,
  agentPath,
  taskPath,
  squadPath,
  detailTabs,
  settingsCard,
  machineText,
  stateNote,
  gatewayModelLink,
  gatewayKeyLink,
  ownerLink,
  machineButtons,
  deleteMachineCard,
  loadMachine,
  section,
  sections,
  listSection,
  addButton,
} from "../common.js";
import { agentForm, noRuntime } from "./agents.js";
import { loadConnectors, bindingsSection, bringsWork } from "./bindings.js";
import { toolsTab } from "./tools.js";
import { scheduleTable, openScheduleEditor } from "./schedules.js";
import { taskList, giveTask } from "./tasks.js";
import { stepList, flowFigure } from "./firstrun.js";
import { logPane } from "./logs.js";
import { agentCostCard } from "./billing.js";

export async function agentView(ctx) {
  const agent = await loadMachine(ctx, api.agent);
  if (!agent) return gone(ctx, "/agents", "Agents", "No such agent");
  ctx.setTitle(
    agent.name,
    agent.description || "",
    avatarOf(agent.name, { agent: true, icon: agent.icon, large: true }),
    // Running is the usual state, so only another one is pointed out.
    agent.state !== "running" ? agentStatePill(agent.state, agent.state_detail) : null,
  );

  const { strip, panel } = detailTabs(
    ctx,
    [
      {
        value: "overview",
        label: "Overview",
        view: overviewTab,
        // A new agent's overview has no figures to pick a range for.
        tools: isNew(agent) ? null : (ctx) => rangePicker(ctx, currentRange()),
      },
      { value: "tasks", label: "Tasks", view: (ctx) => h("div", {}, taskList(ctx, { agentID: ctx.param })) },
      {
        value: "triggers",
        label: "Triggers",
        count: (agent.bindings || []).filter((b) => bringsWork(b.mode)).length + (agent.schedules || []).length,
        view: workTab,
        aliases: ["work", "connectors", "schedules"],
      },
      { value: "tools", label: "Tools", view: toolsTab, aliases: ["skills"] },
      // Only its owner and administrators may read its logs or change it.
      agent.can_edit ? { value: "logs", label: "Logs", view: logPane } : null,
      agent.can_edit ? { value: "settings", label: "Settings", view: settingsTab } : null,
    ].filter(Boolean),
    (tab) => agentPath(agent.id, tab),
    agent,
  );

  return h("div", { class: "grid" }, head(ctx, agent), noRuntime(ctx.state.me), strip, panel);
}

function head(ctx, agent) {
  const controls = [
    agent.running_task_id
      ? link(ctx, taskPath(agent.running_task_id), [h("span", { class: "blip" }), "Working on a task"], {
          class: "pill pill-accent pill-button",
        })
      : null,
    agent.queued ? pill(`${num(agent.queued)} queued`) : null,
  ];
  if (agent.can_edit) controls.push(...machineButtons(ctx, agent, "Its files and memory are kept."));
  // Keera Chat lists only agents that take work from the person.
  const chatURL = ctx.state.me.chat_url;
  if (chatURL && agent.enabled !== false && agent.can_give) {
    controls.push(
      h(
        "a",
        {
          class: "btn",
          href: `${chatURL}/?agent=${encodeURIComponent(agent.id)}`,
          target: "_blank",
          rel: "noopener",
          title: `Start a chat with ${agent.name} in Keera Chat`,
        },
        icon(icons.keeraChat),
        "Chat",
      ),
    );
  }
  if (agent.enabled !== false && agent.can_give) {
    controls.push(
      h(
        "button",
        { class: "btn", title: "Ask it to do something now", onClick: () => giveTask(ctx, { agent }) },
        "Give a task",
      ),
    );
  }

  // On a wide screen the controls move to the topbar; why a machine failed
  // stays here.
  return listHead(stateNote(agent.state, agent.state_detail), controls);
}

async function overviewTab(ctx, agent) {
  if (isNew(agent)) return h("div", {}, agentFlow(agent), getStarted(ctx, agent));
  const stats = agent.stats || {};
  const since = currentRange();
  const period = rangeOf(since).long.toLowerCase();
  // What its machine costs, for those who can change its size.
  const showCost = ctx.state.me.billing && agent.can_edit;
  const [recentRes, act, cost, squads] = await Promise.all([
    api.tasks({ agent_id: agent.id, limit: 8 }).catch(() => ({ data: [] })),
    api.agentActivity(agent.id, since),
    showCost ? api.machineCost(agent).catch(() => null) : null,
    squadsOf(agent),
  ]);
  const keyLink = gatewayKeyLink(ctx, agent);
  const recent = recentRes.data || [];
  const tasks = act.tasks || {};

  return h(
    "div",
    { class: "grid" },
    h(
      "div",
      { class: "grid grid-4" },
      stat("Tasks", num(taskTotal(tasks)), period),
      stat("Failed", num(tasks.failed), period),
      stat("Queued", num(agent.queued), agent.running_task_id ? "and one running" : "none running"),
      stat(
        "Last task",
        stats.last_task_at ? ago(stats.last_task_at) : dash(),
        stats.last_task_at ? dateTime(stats.last_task_at) : "none yet",
      ),
    ),
    tasksCard(act),
    h(
      "div",
      { class: "grid grid-2" },
      h(
        "div",
        { class: "grid", style: { alignSelf: "start" } },
        card(
          "This agent",
          [
            // The fields both an agent and a workspace have come in the same
            // order on both: owner, model, key, then their own, then budget,
            // machine and dates.
            fact("Owner", ownerLink(ctx, agent)),
            fact("Model", gatewayModelLink(ctx, agent.model)),
            keyLink ? fact("API key", keyLink) : null,
            fact(
              "Who may give it work",
              agent.access === "people"
                ? `${ACCESS.people}: ${(agent.allowed_emails || []).join(", ")}`
                : ACCESS[agent.access] || agent.access,
            ),
            squads.length
              ? fact(
                  "Squads",
                  h(
                    "div",
                    { class: "wrap-chips" },
                    squads.map((q) =>
                      link(
                        ctx,
                        squadPath(q.id),
                        [h("span", {}, q.name), q.lead_id === agent.id ? pill("Lead", "accent") : null],
                        { class: "who" },
                      ),
                    ),
                  ),
                )
              : null,
            fact("Budget", agent.budget_micros ? `${money(agent.budget_micros)} a month` : "None of its own"),
            fact("Machine", machineText(agent.class)),
            fact("Created", date(agent.created_at)),
          ],
          { bodyClass: "card-body facts" },
        ),
        cost ? agentCostCard(ctx, cost) : null,
      ),
      h(
        "div",
        { class: "grid", style: { alignSelf: "start" } },
        agent.instructions ? card("Instructions", h("div", { class: "prompt-text" }, agent.instructions)) : null,
        listCard({
          title: "Recent tasks",
          tools: h(
            "a",
            {
              href: agentPath(agent.id, "tasks"),
              onClick: (e) => {
                e.preventDefault();
                ctx.showTab("tasks");
              },
            },
            "All tasks",
          ),
          rows: recent.map((t) => taskRow(ctx, t)),
          emptyTitle: "No tasks yet",
          emptyBody: "Tasks from chats, schedules, squads and folders show here.",
        }),
      ),
    ),
  );
}

/** isNew is whether an agent has never had a task, and the person may set
 *  it up. Its overview then shows how to put it to work, since its stats and
 *  task lists would all be empty. */
function isNew(agent) {
  return !(agent.stats || {}).last_task_at && agent.can_edit;
}

// A side of the agent's graphic shows this many, then how many more.
const FLOW_MAX = 4;

/** agentFlow is the agent's own graphic: where its work comes from and what
 *  it works in, so far. It fills in as the steps below it are done. */
function agentFlow(agent) {
  const bindings = agent.bindings || [];
  const bound = (b) => ({ label: b.label || b.connection_name, mark: kindMark(b.kind) });
  const from = [
    ...bindings.filter((b) => bringsWork(b.mode)).map(bound),
    ...(agent.schedules || []).map((sc) => ({ label: sc.description, mark: icon(icons.schedules) })),
  ];
  const to = bindings.filter((b) => !bringsWork(b.mode)).map(bound);
  const builtins = (agent.builtins || []).length;
  return flowFigure({
    from: capped(from, { label: "A chat, folder or mailbox", mark: icon(icons.triggers), empty: true }),
    to: [
      ...capped(to, { label: "A service, if it needs one", mark: icon(icons.tool), empty: true }, FLOW_MAX - 1),
      // Keera Gateway carries the same mark as Keera Agents.
      { label: "Keera Gateway", mark: brandMark(18) },
    ],
    mark: avatarOf(agent.name, { agent: true, icon: agent.icon, large: true }),
    name: agent.name,
    facts: [
      { label: agent.model, icon: icons.cloud },
      agent.instructions ? { label: "Instructions", icon: icons.docs } : null,
      builtins ? { label: `${builtins} built-in ${plural(builtins, "tool")}`, icon: icons.tool } : null,
      { label: "Own machine", icon: icons.terminal },
    ].filter(Boolean),
    caption:
      "The chats, folders, mailboxes and schedules it takes work from show on the left. " +
      "The services it may use, from its Tools tab, show on the right.",
  });
}

/** capped is items cut to max, the last saying how many more, or empty
 *  alone when there are none. */
function capped(items, empty, max = FLOW_MAX) {
  if (!items.length) return [empty];
  if (items.length <= max) return items;
  const more = items.length - max + 1;
  return [...items.slice(0, max - 1), { label: `${more} more`, mark: icon(icons.more) }];
}

/** getStarted is what a new agent's owner does next, in the order of its
 *  graphic: where its work comes from, what it works in, and its first task. */
function getStarted(ctx, agent) {
  const chatURL = ctx.state.me.chat_url;
  const bindings = agent.bindings || [];
  return stepList([
    {
      title: "Choose where its work comes from",
      icon: icons.triggers,
      done: bindings.some((b) => bringsWork(b.mode)) || (agent.schedules || []).length > 0,
      body:
        "On its Triggers tab: a chat it answers in, a folder or mailbox whose new items become its tasks, " +
        "or a schedule.",
      action: { label: "Open Triggers", run: () => ctx.showTab("triggers") },
    },
    {
      title: "Choose the services it works in, if it needs any",
      icon: icons.tool,
      done: bindings.some((b) => !bringsWork(b.mode)),
      body: "On its Tools tab: services such as Google Drive, GitHub or Jira that it may read or change.",
      action: { label: "Open Tools", run: () => ctx.showTab("tools") },
      // Many agents need only their built-in tools, so it is never the step
      // to do next.
      skipped: true,
    },
    {
      title: "Give it a first task",
      icon: icons.send,
      done: false,
      body: chatURL ? "Ask it here, or chat with it in Keera Chat." : "Ask it here, or mention it in a chat.",
      action: { label: "Give a task", run: () => giveTask(ctx, { agent }) },
      also:
        chatURL && agent.can_give
          ? { label: "Chat", run: () => window.open(`${chatURL}/?agent=${encodeURIComponent(agent.id)}`, "_blank") }
          : null,
    },
  ]);
}

/** taskRow is a task in a short list: its prompt, source and state. With
 *  agent, it also names the agent, for lists of many agents' tasks. */
export function taskRow(ctx, t, { agent = false } = {}) {
  const who = agent
    ? [
        h(
          "span",
          { class: "source", title: "Agent" },
          icon(agentIconPath(t.agent_icon)),
          h("span", { class: "nowrap" }, t.agent_name),
        ),
        h("span", {}, "·"),
      ]
    : [];
  return miniRow(
    ctx,
    taskPath(t.id),
    firstLine(t.prompt, 90) || "Untitled task",
    [...who, sourceCell(t), h("span", {}, "·"), stamp(t.created_at, { cls: "nowrap" })],
    taskStatePill(t.state),
  );
}

async function settingsTab(ctx, agent) {
  const form = await agentForm(ctx, agent);
  const settings = settingsCard(
    ctx,
    form.el,
    async () => {
      const saved = await api.updateAgent(agent.id, form.values());
      // A new machine size or isolation needs a new machine, at once.
      if (saved?.state === "starting" && agent.state !== "starting") {
        return agent.running_task_id
          ? "Changes saved. Its machine restarts now, and its task under way starts over."
          : "Changes saved. Its machine restarts now.";
      }
      return "Changes saved. A running agent picks them up with its next task.";
    },
    form.cost,
  );

  // A form as wide as the screen is hard to read down.
  return h(
    "div",
    { class: "grid", style: { maxWidth: "820px" } },
    settings,
    takeOverCard(ctx, agent),
    deleteMachineCard(
      ctx,
      agent,
      "Stops its machine, deletes its files and memory, and revokes its key. Its tasks stay in Tasks.",
      "Its machine, files, memory, connectors and schedules go with it.",
    ),
  );
}

/** takeOverCard lets an administrator become the owner, as when the owner
 *  left and the agent was stopped. Null for anyone else. */
function takeOverCard(ctx, agent) {
  if (!isAdmin(ctx) || agent.owner_id === ctx.state.me.user_id) return null;
  return actionCard(
    "Take over this agent",
    `Its owner is ${agent.owner_email}. Take it over if they have left or can no longer look after it.`,
    h(
      "button",
      {
        class: "btn",
        onClick: () =>
          confirm({
            title: `Take over ${agent.name}?`,
            body:
              "You become its owner, and it gets a new API key in your name. " +
              "What it spends and does from now on counts as yours.",
            confirmLabel: "Take over",
            onConfirm: () => api.takeOverAgent(agent.id),
            done: `${agent.name} is yours now`,
            ctx,
          }),
      },
      "Take over",
    ),
  );
}

/** workTab is where the agent takes work: schedules, chats, watched folders
 *  and mailboxes, and squads. */
async function workTab(ctx, agent) {
  const [connectors, squads] = await Promise.all([loadConnectors(), squadsOf(agent)]);
  return sections(
    schedulesSection(ctx, agent),
    bindingsSection(ctx, agent, connectors, { work: true, title: "Channels" }),
    squadsSection(ctx, agent, squads),
  );
}

/** squadsOf is the squads the agent is in, or none when they cannot be
 *  read. */
async function squadsOf(agent) {
  const res = await api.squads().catch(() => ({ data: [] }));
  return (res.data || []).filter((q) => q.members.some((m) => m.id === agent.id));
}

function schedulesSection(ctx, agent) {
  return section(
    "Schedules",
    agent.can_edit ? addButton("Create schedule", () => openScheduleEditor(ctx, { agent, onSaved: ctx.reload })) : null,
    scheduleTable(ctx, agent.schedules || [], { agent, onChange: ctx.reload }),
  );
}

/** squadsSection lists the squads the agent takes cards from. Members are
 *  chosen on a squad's page. */
function squadsSection(ctx, agent, squads) {
  return listSection(
    "Squads",
    null,
    squads.map((q) =>
      miniRow(
        ctx,
        squadPath(q.id),
        q.name,
        firstLine(q.goal, 90) || `${q.members.length} ${plural(q.members.length, "member")}`,
        q.lead_id === agent.id ? pill("Lead", "accent") : null,
      ),
    ),
    ["In no squad", ["Add it to one on the squad's page, under ", link(ctx, "/squads", "Squads"), "."]],
  );
}
