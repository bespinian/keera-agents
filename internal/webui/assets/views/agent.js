// One agent: its state and controls, and a tab each for what it is, how it
// is set up, where it takes work, when it runs, what it did and what it
// printed.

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
  banner,
  confirm,
  link,
  card,
  actionCard,
  listCard,
  miniRow,
  isAdmin,
  plural,
  sectionHead,
  avatarOf,
  agentIconPath,
  currentRange,
  rangeOf,
  rangePicker,
} from "../ui.js";
import {
  agentStatePill,
  BUILTINS,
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
} from "../common.js";
import { agentForm, noRuntime } from "./agents.js";
import { bindingsTab } from "./bindings.js";
import { skillsTab } from "./skills.js";
import { scheduleTable, openScheduleEditor } from "./schedules.js";
import { taskList, giveTask } from "./tasks.js";
import { stepList } from "./firstrun.js";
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
        tools: (ctx) => rangePicker(ctx, currentRange()),
      },
      { value: "settings", label: "Settings", view: settingsTab },
      { value: "skills", label: "Skills", count: (agent.skills || []).length, view: skillsTab },
      { value: "connectors", label: "Connectors", count: (agent.bindings || []).length, view: bindingsTab },
      { value: "schedules", label: "Schedules", count: (agent.schedules || []).length, view: schedulesTab },
      { value: "tasks", label: "Tasks", view: (ctx) => h("div", {}, taskList(ctx, { agentID: ctx.param })) },
      // Only its owner and administrators may read its logs.
      agent.can_edit ? { value: "logs", label: "Logs", view: logPane } : null,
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
  const stats = agent.stats || {};
  const since = currentRange();
  const period = rangeOf(since).long.toLowerCase();
  // What its machine costs, for those who can change its size.
  const showCost = ctx.state.me.billing && agent.can_edit;
  const [recentRes, act, cost, squadsRes] = await Promise.all([
    api.tasks({ agent_id: agent.id, limit: 8 }).catch(() => ({ data: [] })),
    api.agentActivity(agent.id, since),
    showCost ? api.machineCost(agent).catch(() => null) : null,
    api.squads().catch(() => ({ data: [] })),
  ]);
  const squads = (squadsRes.data || []).filter((q) => q.members.some((m) => m.id === agent.id));
  const keyLink = gatewayKeyLink(ctx, agent);
  const recent = recentRes.data || [];
  const tasks = act.tasks || {};

  return h(
    "div",
    { class: "grid" },
    // A new agent says how to put it to work, until its first task.
    !stats.last_task_at && !recent.length && agent.can_edit ? getStarted(ctx, agent) : null,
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
            agent.transcription_model || (agent.ask_models || []).length
              ? fact(
                  "Other models",
                  h(
                    "div",
                    { class: "wrap-chips" },
                    agent.transcription_model ? pill(`${agent.transcription_model} (transcription)`) : null,
                    (agent.ask_models || []).map((m) => pill(`${m} (to ask)`)),
                  ),
                )
              : null,
            keyLink ? fact("API key", keyLink) : null,
            (agent.builtins || []).length
              ? fact(
                  "Tools",
                  h(
                    "div",
                    { class: "wrap-chips" },
                    agent.builtins.map((b) => pill((BUILTINS[b] || [b])[0])),
                  ),
                )
              : null,
            agent.mcp_servers
              ? fact(
                  "MCP servers",
                  agent.mcp_servers.length
                    ? h(
                        "div",
                        { class: "wrap-chips" },
                        agent.mcp_servers.map((m) => pill(m)),
                      )
                    : h("span", { class: "faint" }, "None"),
                )
              : null,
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

/** getStarted is what a new agent's owner does next: where it works, when,
 *  and its first task. */
function getStarted(ctx, agent) {
  const chatURL = ctx.state.me.chat_url;
  return stepList([
    {
      title: "Connect it where it works",
      icon: icons.connections,
      done: (agent.bindings || []).length > 0,
      body: "A chat it answers in, a folder it watches, or a repository it codes in.",
      action: { label: "Open Connectors", run: () => ctx.showTab("connectors") },
    },
    {
      title: "Run it on a schedule, if you like",
      icon: icons.schedules,
      done: (agent.schedules || []).length > 0,
      body: "If it should work on its own, such as a summary every morning.",
      action: { label: "Add a schedule", run: () => ctx.showTab("schedules") },
      // Optional, so never the step to do next.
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
  if (!agent.can_edit) {
    return banner("info", "Only its owner or an administrator can change this agent.");
  }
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

function schedulesTab(ctx, agent) {
  const schedules = agent.schedules || [];
  return h(
    "div",
    { class: "stack", style: { gap: "12px" } },
    sectionHead(
      `${schedules.length} ${plural(schedules.length, "schedule")}`,
      agent.can_edit
        ? h(
            "button",
            {
              class: "btn btn-primary",
              onClick: () => openScheduleEditor(ctx, { agent, onSaved: ctx.reload }),
            },
            icon(icons.plus),
            "New schedule",
          )
        : null,
      { margin: "0" },
    ),
    scheduleTable(ctx, schedules, { agent, onChange: ctx.reload }),
  );
}
