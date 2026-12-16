// An agent's connectors: the chats it answers in, the folders and mailboxes
// it watches, the folders it works in, its repositories and the services it
// calls, each through one of the organisation's connectors. The API calls each
// of these a binding. Those that bring work show on the agent's Triggers tab,
// the rest on its Tools tab.

import { api } from "../api.js";
import {
  h,
  table,
  field,
  formModal,
  fail,
  confirm,
  iconButton,
  icon,
  icons,
  kindMark,
  replace,
  pill,
  stamp,
  dash,
  link,
  plural,
  banner,
  isAdmin,
  lowerFirst,
  fold,
  checkRow,
  ticked,
} from "../ui.js";
import { kindLabel, section, addButton, MODES } from "../common.js";

/** loadConnectors is the organisation's connectors and the kinds there are,
 *  for bindingsSection. */
export async function loadConnectors() {
  const [conns, kinds] = await Promise.all([
    api.connections().catch(() => ({ data: [] })),
    api.connectionKinds().catch(() => ({ data: [] })),
  ]);
  return { all: conns.data || [], kinds: kinds.data || [] };
}

/** WORK_MODES give an agent tasks: a chat it answers in, and a folder or
 *  mailbox it watches. The others are what it may use. */
export const WORK_MODES = ["chat", "watch", "inbox"];

/** bringsWork is true for the modes in WORK_MODES. */
export const bringsWork = (mode) => WORK_MODES.includes(mode);

/** watches is true for the modes that turn what arrives into tasks, each
 *  with the instructions the binding gives. */
const watches = (mode) => mode === "watch" || mode === "inbox";

/** bindingsSection is the agent's bindings of one side: with work, where it
 *  takes work; without, what it may use. extra rows, such as the gateway's
 *  MCP servers, join them, shaped as bindingRow's. buttons go beside
 *  Connect, and note under the table. */
export function bindingsSection(ctx, agent, { all, kinds }, { work, title, extra = [], buttons = [], note }) {
  const workspace = agent.kind === "workspace";
  // Only connectors it can use on this side: a workspace has no use for a
  // chat or an app such as Open WebUI.
  const connections = all.filter((c) => {
    const kind = kinds.find((k) => k.kind === c.kind);
    // The form takes a kind it does not know for a chat.
    if (!kind) return work && !workspace;
    return modesFor(kind, workspace).some((m) => bringsWork(m) === work);
  });
  const bindings = (agent.bindings || []).filter((b) => bringsWork(b.mode) === work);
  const noShell = lacksShell(agent) && bindings.some((b) => b.mode === "repo");
  const edit = (b) => bindingForm(ctx, agent, connections, kinds, b, work);

  const add = agent.can_edit && connections.length ? addButton("Connect", () => edit(null)) : null;

  return section(
    title,
    h("div", { class: "row-tight" }, buttons, add),
    !all.length
      ? banner(
          "info",
          "This organisation has no connectors yet, such as to a chat, a file store or a CRM. ",
          isAdmin(ctx)
            ? ["Add one on the ", link(ctx, "/connectors", "Connectors"), " page first."]
            : "An administrator adds them.",
        )
      : null,
    noShell ? banner("warn", NO_SHELL) : null,
    table(
      [
        {
          label: work ? "Where" : "What",
          sortKey: (r) => r.name.toLowerCase(),
          cell: (r) =>
            h(
              "div",
              { class: "row" },
              h("span", { class: "tile-mark tile-mark-sm" }, r.mark),
              h("div", { class: "stack" }, h("strong", {}, r.name), h("span", { class: "faint small" }, r.sub)),
            ),
        },
        { label: "Mode", shrink: true, sortKey: (r) => r.modeName, cell: (r) => r.mode },
        { label: "What it does", cell: (r) => r.what },
        {
          label: "Added",
          shrink: true,
          num: true,
          sortKey: (r) => r.created_at || "",
          sortDir: "desc",
          cell: (r) => (r.created_at ? stamp(r.created_at) : dash()),
        },
        { label: "", shrink: true, cell: (r) => r.actions },
      ],
      [...bindings.map((b) => bindingRow(ctx, agent, kinds, b, edit)), ...extra],
      {
        sortBy: "Added",
        sortDir: "desc",
        emptyTitle: work ? "No channels yet" : "No services yet",
        emptyBody: work
          ? "A chat it answers in, or a folder or mailbox whose new files or mail become its tasks."
          : "Folders it works in, repositories it codes in, and services it calls, such as Jira or AWS.",
      },
    ),
    note ? h("div", { class: "hint" }, note) : null,
  );
}

/** bindingRow is how a binding shows in bindingsSection's table: { name,
 *  sub, mark, mode, modeName, what, created_at, actions }. edit opens its
 *  form. */
function bindingRow(ctx, agent, kinds, b, edit) {
  const name = nameOf(b, kinds);
  return {
    name,
    sub: [
      b.connection_name,
      " · ",
      kindLabel(b.kind, kinds),
      b.label && b.target !== b.label ? [" · ", h("span", { class: "mono" }, targetText(b, kinds))] : null,
    ],
    mark: kindMark(b.kind, kinds),
    mode: modePill(b),
    modeName: b.mode,
    what: bindingWhat(b, kinds),
    created_at: b.created_at,
    actions: agent.can_edit
      ? h(
          "div",
          { class: "row-tight" },
          iconButton(icons.pencil, "Edit this connection", () => edit(b), { label: `Edit ${name}` }),
          iconButton(
            icons.trash,
            "Disconnect it from here",
            () =>
              confirm({
                title: `Disconnect ${agent.name} from ${name}?`,
                body:
                  // The organisation's connector stays: only this link goes.
                  (isApp(b, kinds)
                    ? `${agent.name} no longer shows in ${b.connection_name}. Its tasks stay in Tasks.`
                    : b.mode === "chat"
                      ? `${agent.name} stops answering there. Schedules that reply there keep their results in Tasks.`
                      : b.mode === "repo"
                        ? `${agent.name} can no longer clone or push to it. Its branches and pull requests stay.`
                        : isApiMode(b.mode)
                          ? `${agent.name} loses the tools of this connector. What it changed there stays.`
                          : b.mode === "inbox"
                            ? `${agent.name} stops watching this mailbox. Its mail stays where it is.`
                            : `${agent.name} stops using this folder. Its files stay where they are.`) +
                  ` The ${b.connection_name} connector stays.`,
                confirmLabel: "Disconnect",
                danger: true,
                onConfirm: () => api.deleteBinding(b.id),
                done: "Disconnected",
                ctx,
              }),
            { danger: true, label: `Disconnect from ${name}` },
          ),
        )
      : null,
  };
}

/** bindingWhat says what a binding has the agent do: a watch's
 *  instructions, or what its mode means. */
export function bindingWhat(b, kinds) {
  if (watches(b.mode) && b.prompt) return h("div", { class: "faint clamp-2" }, b.prompt);
  return h(
    "span",
    { class: "faint" },
    isApp(b, kinds)
      ? `Answers the people who may give it work, in ${kindLabel(b.kind, kinds)}.`
      : b.mode === "chat" && b.target === "*"
        ? "Answers wherever it is asked, but cannot post on its own."
        : (MODES[b.mode] || ["", ""])[1],
    b.tools ? h("span", { title: b.tools.join(", ") }, ` Only ${b.tools.length} ${plural(b.tools.length, "tool")}.`) : null,
  );
}

const NO_SHELL =
  "This agent has no shell, so it cannot clone repositories, only work with their issues and pull requests. " +
  "Turn on Shell under Built-in tools.";

/** modePill names a binding's mode: those that bring work stand out, and
 *  write warns. */
export function modePill(b) {
  const tone = b.mode === "chat" ? "accent" : b.mode === "write" || b.mode === "inbox" ? "warn" : "";
  return pill((MODES[b.mode] || [b.mode])[0], tone);
}

/** isApiMode is true for the modes that use an API connector's tools. */
const isApiMode = (m) => m === "read" || m === "write";

/** nameOf is how a binding shows: its display name, or where it points. */
const nameOf = (b, kinds) => b.label || targetText(b, kinds);

/** isApp is true for a binding to an app that calls Keera Agents, such as
 *  Open WebUI: the agent answers there, in the mode chat. */
function isApp(b, kinds) {
  return !!(kinds.find((k) => k.kind === b.kind) || {}).app;
}

export function targetText(b, kinds) {
  if (isApp(b, kinds)) return `Every chat in ${kindLabel(b.kind, kinds)}`;
  if (b.target !== "*") return b.target;
  return b.mode === "chat" ? "Every chat the bot is in" : `All of ${kindLabel(b.kind, kinds)}`;
}

/** firstSentence is what a tool does, from the description its model reads. */
function firstSentence(text) {
  return (text || "").split(/(?<=\.)\s/)[0];
}

/** lacksShell is true for an agent without a shell, which cannot clone a
 *  repository. A workspace's person has a terminal of their own. */
function lacksShell(agent) {
  return agent.kind !== "workspace" && !(agent.builtins || []).includes("shell");
}

/** modesFor lists what an agent can do with a kind's connector. An app,
 *  such as Open WebUI, is a chat too. A workspace takes no tasks, so it
 *  neither answers chats nor watches folders. */
export function modesFor(kind, workspace = false) {
  if (!kind) return [];
  return [
    ...((kind.chat || kind.app) && !workspace ? ["chat"] : []),
    ...(kind.files ? (workspace ? ["files"] : ["watch", "files"]) : []),
    ...(kind.code ? ["repo"] : []),
    ...(kind.api ? ["read", "write"] : []),
    ...(kind.inbox && !workspace ? ["inbox"] : []),
  ];
}

/** bindingForm connects the agent to a connector, or, given a binding b,
 *  edits it. work offers the modes that bring work, or else those it uses.
 *  An edit keeps the connector, and of the modes only read and write trade
 *  places. */
function bindingForm(ctx, agent, connections, kinds, b, work) {
  const kindOf = (c) => kinds.find((k) => k.kind === c.kind) || { kind: c.kind, chat: true };
  if (b) {
    connections = [
      connections.find((c) => c.id === b.connection_id) || {
        id: b.connection_id,
        name: b.connection_name,
        kind: b.kind,
      },
    ];
  }
  const connection = h(
    "select",
    { class: "select", disabled: !!b },
    connections.map((c) => h("option", { value: c.id }, `${c.name} · ${kindLabel(c.kind, kinds)}`)),
  );
  const mode = h("select", { class: "select" });
  const target = h("input", { class: "input", autocomplete: "off", spellcheck: "false" });
  const label = h("input", { class: "input", placeholder: "Sales team chat" });
  const prompt = h("textarea", {
    class: "input",
    rows: 4,
    placeholder: "Read the invoice, check it against its purchase order, and move it to /Checked.",
  });

  const targetHint = h("div", { class: "hint" });
  const actsAs = h("div", { class: "hint" });
  const targetLabel = h("label", {}, "Target");
  const browse = h("button", {
    type: "button",
    class: "btn",
    onClick: () => (kindOf(chosen()).channels ? openChannels() : openFolders()),
  });
  const browser = h("div", { class: "field", hidden: true });
  const targetField = h(
    "div",
    { class: "field" },
    targetLabel,
    h("div", { class: "row-tight" }, target, browse),
    targetHint,
  );
  target.id = "binding-target";
  targetLabel.setAttribute("for", target.id);
  const promptHint = h("div", { class: "hint" }, "The file comes with the task.");
  const promptField = field("What to do with each new file", prompt, promptHint);
  const promptLabel = promptField.querySelector("label");
  const shellHint = banner("warn", NO_SHELL);

  // The tools of an API connector it may use. All of them is the default,
  // and takes tools the connector gains later too.
  const toolsAll = checkRow("All its tools", "Also tools added to it later.", !b?.tools);
  const toolsGrid = h("div", { class: "check-grid" });
  const toolsSummary = h("span", {});
  const toolsFold = fold(toolsSummary, h("div", { class: "stack", style: { gap: "8px" } }, toolsAll.el, toolsGrid));
  let toolRows = [];

  /** syncTools lists the tools the chosen connector and mode give, keeping
   *  what was ticked when only the mode changes. */
  function syncTools() {
    const kind = kindOf(chosen());
    const write = mode.value === "write" || mode.value === "inbox";
    const was = new Map(toolRows.map((x) => [x.name, x.input.checked]));
    // Only API kinds have tools, and only the modes read, write and inbox
    // use them.
    const tools =
      isApiMode(mode.value) || mode.value === "inbox" ? (kind.tools || []).filter((t) => write || !t.write) : [];
    toolsFold.hidden = !tools.length;
    toolRows = tools.map((t) => ({
      name: t.name,
      ...checkRow(
        [firstSentence(t.description), t.write ? [" ", pill("Writes", "warn")] : null],
        `${kind.kind}_${t.name}`,
        was.get(t.name) ?? b?.tools?.includes(t.name) ?? true,
      ),
    }));
    toolRows.forEach((x) => x.input.addEventListener("change", syncPicked));
    replace(
      toolsGrid,
      toolRows.map((x) => x.el),
    );
    syncPicked();
  }

  /** syncPicked shows the tools to pick unless all are, and counts them. */
  function syncPicked() {
    toolsGrid.hidden = toolsAll.input.checked;
    toolsSummary.textContent = toolsAll.input.checked
      ? "Tools: all"
      : `Tools: ${ticked(toolRows).length} of ${toolRows.length}`;
  }
  toolsAll.input.addEventListener("change", syncPicked);

  const chosen = () => connections.find((c) => c.id === connection.value);

  function syncConnection() {
    const kind = kindOf(chosen());
    const c = chosen() || {};
    actsAs.hidden = !c.per_user;
    replace(
      actsAs,
      c.per_user
        ? "It acts as whoever gives the agent work, with their own account; a watch acts as you. " +
            "Each person connects their account under Connectors." +
            (c.account ? "" : " Connect yours before adding it.")
        : "",
    );
    const keep = mode.value || b?.mode;
    const modes = modesFor(kind, agent.kind === "workspace").filter(
      (m) => bringsWork(m) === work && (!b || m === b.mode || (isApiMode(m) && isApiMode(b.mode))),
    );
    replace(
      mode,
      modes.map((m) => h("option", { value: m, selected: m === keep }, `${MODES[m][0]}: ${MODES[m][1]}`)),
    );
    mode.disabled = modes.length < 2 && !!b;
    targetLabel.textContent = kind.target_label || (kind.code ? "Repository" : kind.files ? "Folder" : "Conversation");
    // An API kind with nothing to narrow to reaches all it can, and an app
    // has nothing to narrow to.
    targetField.hidden = (!!kind.api && !kind.target_label) || !!kind.app;
    browse.hidden = !kind.files && !kind.channels;
    replace(browse, icon(kind.channels ? icons.chat : icons.folder), "Browse");
    browser.hidden = true;
    syncMode();
  }

  function syncMode() {
    const kind = kindOf(chosen());
    const chat = mode.value === "chat";
    const any = chat || (kind.api && kind.any_target);
    promptField.hidden = !watches(mode.value);
    const mail = mode.value === "inbox";
    promptLabel.textContent = mail ? "What to do with each new email" : "What to do with each new file";
    promptHint.textContent = mail
      ? "The sender, subject and message id come with the task. Mail sent by machines, such as out-of-office replies, is left alone."
      : "The file comes with the task.";
    prompt.placeholder = mail
      ? "Answer questions about our products from the FAQ folder. Forward anything about invoices to accounting@acme.com."
      : "Read the invoice, check it against its purchase order, and move it to /Checked.";
    shellHint.hidden = !(mode.value === "repo" && lacksShell(agent));
    target.placeholder = any ? "*" : "";
    replace(
      targetHint,
      kind.target_help || "",
      any
        ? [
            kind.target_help ? " " : "",
            h("code", {}, "*"),
            chat
              ? " is every conversation the bot is in, direct messages included. It only answers there. " +
                "To have it post on its own, such as a schedule's results, name a channel" +
                (kind.channels ? " or your direct messages (Browse)." : ".")
              : " is everything the connector reaches.",
          ]
        : null,
    );
    if (chat && !target.value) target.value = "*";
    if (!any && target.value === "*") target.value = "";
    syncTools();
  }

  connection.addEventListener("change", () => {
    target.value = "";
    toolRows = [];
    toolsAll.input.checked = true;
    syncConnection();
  });
  mode.addEventListener("change", syncMode);
  if (b) {
    target.value = b.target;
    label.value = b.label;
    prompt.value = b.prompt;
  }
  syncConnection();

  /** useTarget fills in what a picker chose. */
  function useTarget(id, name) {
    target.value = id;
    if (!label.value) label.value = name;
    browser.hidden = true;
    target.focus();
  }

  /** openChannels lists where the bot can post: direct messages with you,
   *  then its channels. */
  async function openChannels() {
    browser.hidden = false;
    replace(browser, h("div", { class: "faint small" }, "Loading channels…"));
    let res;
    try {
      res = await api.channels(connection.value);
    } catch (err) {
      replace(browser, banner("bad", err.message));
      return;
    }
    const items = res.data || [];
    replace(
      browser,
      res.notice ? banner("warn", res.notice) : null,
      items.length
        ? h(
            "div",
            { class: "folder-list" },
            items.map((c) =>
              h(
                "button",
                {
                  type: "button",
                  class: "folder-item",
                  onClick: () => useTarget(c.id, c.name),
                },
                icon(c.direct ? icons.person : icons.chat),
                h("span", {}, c.name),
                h("span", { class: "spacer" }),
                c.private ? h("span", { class: "faint small" }, "private") : null,
              ),
            ),
          )
        : h("div", { class: "faint small" }, "The bot is in no channels yet. Invite it to one first."),
    );
  }

  /** openFolders is a small file browser over the connector's folders. */
  async function openFolders() {
    const trail = [{ id: "", name: "Top" }];
    browser.hidden = false;
    async function list() {
      const here = trail[trail.length - 1];
      replace(browser, h("div", { class: "faint small" }, "Loading folders…"));
      let items;
      try {
        items = ((await api.folders(connection.value, here.id)).data || []).filter((f) => f.folder);
      } catch (err) {
        replace(browser, banner("bad", err.message));
        return;
      }
      const path =
        "/" +
        trail
          .slice(1)
          .map((t) => t.name)
          .join("/");
      replace(
        browser,
        h(
          "div",
          { class: "row", style: { marginBottom: "6px", flexWrap: "wrap" } },
          trail.length > 1
            ? iconButton(icons.back, "Up one folder", () => {
                trail.pop();
                list();
              })
            : null,
          h("span", { class: "mono small" }, path),
          h("div", { class: "spacer" }),
          // The top is where every folder lives, not one to watch.
          trail.length === 1
            ? null
            : h(
                "button",
                {
                  type: "button",
                  class: "btn btn-sm btn-primary",
                  onClick: () => useTarget(here.id, path),
                },
                "Use this folder",
              ),
        ),
        items.length
          ? h(
              "div",
              { class: "folder-list" },
              items.map((f) =>
                h(
                  "button",
                  {
                    type: "button",
                    class: "folder-item",
                    onClick: () => {
                      trail.push({ id: f.id, name: f.name });
                      list();
                    },
                  },
                  icon(icons.folder),
                  h("span", {}, f.name),
                  h("span", { class: "spacer" }),
                  icon(icons.right),
                ),
              ),
            )
          : h("div", { class: "faint small" }, "No folders in here."),
      );
    }
    list();
  }

  formModal({
    title: b ? `Edit ${nameOf(b, kinds)}` : `Connect ${agent.name}`,
    wide: true,
    body: h(
      "form",
      {},
      field("Connector", connection, actsAs),
      field("Mode", mode),
      shellHint,
      targetField,
      browser,
      field("Display name", label, "Optional. How it shows here, such as #sales or Invoices."),
      promptField,
      toolsFold,
    ),
    submitLabel: b ? "Save" : "Connect",
    done: b ? "Saved" : "Connected",
    ctx,
    submit: () => {
      if (targetField.hidden) target.value = "*";
      if (!target.value.trim()) fail(target, `Fill in the ${lowerFirst(targetLabel.textContent)}.`);
      if (watches(mode.value) && !prompt.value.trim()) {
        fail(prompt, `Say what the agent should do with each new ${mode.value === "inbox" ? "email" : "file"}.`);
      }
      // null is all of them, including tools added later.
      const tools = toolsFold.hidden || toolsAll.input.checked ? null : ticked(toolRows);
      if (tools && !tools.length) fail(toolsAll.input, "Choose at least one tool, or all of them.");
      const body = {
        target: target.value.trim(),
        label: label.value.trim(),
        mode: mode.value,
        prompt: watches(mode.value) ? prompt.value.trim() : "",
        tools,
      };
      if (b) return api.updateBinding(b.id, body);
      return api.addBinding(agent, { connection_id: connection.value, ...body });
    },
  });
}
