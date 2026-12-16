// Words, tones and small cells that several screens share, so an agent's or
// a task's state reads the same everywhere.

import {
  h,
  isAdmin,
  pill,
  card,
  icon,
  icons,
  duration,
  num,
  tabs,
  replace,
  loading,
  banner,
  field,
  fold,
  busyButton,
  toast,
  confirm,
  iconButton,
  formModal,
  checkRow,
  ticked,
  empty,
  emptyCard,
  actionCard,
  money,
  every,
  plural,
  sectionHead,
} from "./ui.js";
import { api, found } from "./api.js";
import { areaChart } from "./chart.js";
import { hourCost } from "./views/billing.js";

/** gatewayAnchor links a page of Keera Gateway, opened in a new tab, or is
 *  null when the panel does not know where the gateway is. */
function gatewayAnchor(ctx, path, label, title, cls) {
  const base = ctx.state.me.gateway_url;
  if (!base) return null;
  return h("a", { class: cls, href: base + path, target: "_blank", rel: "noopener", title }, label);
}

/** gatewayLink is a button that opens a page of Keera Gateway. */
export function gatewayLink(ctx, path, label, title) {
  return gatewayAnchor(ctx, path, label, title, "btn");
}

/** gatewayModelLink is a model's name, linked to the model in Keera Gateway
 *  when the panel knows where that is. */
export function gatewayModelLink(ctx, alias) {
  return gatewayAnchor(ctx, `/models/${encodeURIComponent(alias)}`, alias, `${alias} in Keera Gateway`) || alias;
}

/** gatewayKeyLink links an agent's or a workspace's key in Keera Gateway,
 *  with its requests, usage and spend. Only those who may change it get the
 *  key's id. */
export function gatewayKeyLink(ctx, a) {
  if (!a.gateway_key_id) return null;
  return gatewayAnchor(
    ctx,
    `/keys/${encodeURIComponent(a.gateway_key_id)}`,
    a.gateway_key_id,
    `${a.name}'s API key in Keera Gateway`,
  );
}

/** ownerLink is the owner of an agent or a workspace by name, linked to them
 *  in Keera Gateway for administrators, who alone may open that page. */
export function ownerLink(ctx, a) {
  const label = a.owner_name || a.owner_email;
  const linked =
    a.owner_id && isAdmin(ctx)
      ? gatewayAnchor(ctx, `/users/${encodeURIComponent(a.owner_id)}`, label, `${a.owner_email} in Keera Gateway`)
      : null;
  return linked || h("span", { title: a.owner_email }, label);
}

/** machineButtons start, stop and restart an agent's or a workspace's
 *  machine; kept says what a stop keeps. They go by whether it is turned on,
 *  not by its state: one asleep or failed is still on, and can be stopped. */
export function machineButtons(ctx, m, kept) {
  const act = (action, done) => async () => {
    await api.machineAction(m, action);
    toast(`${m.name} ${done}`, "good");
    ctx.reload();
  };
  if (m.enabled === false)
    return [busyButton({ title: "Start its machine" }, [icon(icons.play), "Start"], act("start", "is starting"))];
  // A stop cancels the agent's work, so it asks first when there is some.
  const queued = m.queued || 0;
  const work = [
    m.running_task_id ? "its task under way" : null,
    queued ? `${num(queued)} ${plural(queued, "task")} waiting` : null,
  ].filter(Boolean);
  const stop = work.length
    ? () =>
        confirm({
          title: `Stop ${m.name}?`,
          body: `This cancels ${work.join(" and ")}. ${kept}`,
          confirmLabel: "Stop",
          danger: true,
          onConfirm: act("stop", "is stopping"),
        })
    : act("stop", "is stopping");
  return [
    busyButton({ title: `Stop its machine. ${kept}` }, [icon(icons.stop), "Stop"], stop),
    busyButton(
      { title: `Stop its machine and start it again. ${kept}` },
      [icon(icons.restart), "Restart"],
      act("restart", "is restarting"),
    ),
  ];
}

/** deleteMachineCard deletes an agent or a workspace, after asking: note
 *  says what goes, and body asks again. */
export function deleteMachineCard(ctx, m, note, body) {
  const noun = m.kind === "workspace" ? "workspace" : "agent";
  return actionCard(
    `Delete this ${noun}`,
    note,
    h(
      "button",
      {
        class: "btn btn-danger",
        onClick: () =>
          confirm({
            title: `Delete ${m.name}?`,
            body: `${body} This cannot be undone.`,
            confirmLabel: `Delete ${noun}`,
            danger: true,
            onConfirm: () => api.deleteMachine(m),
            done: () => {
              ctx.navigate(`/${noun}s`);
              return `${m.name} deleted`;
            },
          }),
      },
      `Delete ${noun}`,
    ),
  );
}

/** machinePath is an agent's or a workspace's screen, by its kind, or one of
 *  its tabs. */
export function machinePath(kind, id, tab) {
  return kind === "workspace" ? workspacePath(id, tab) : agentPath(id, tab);
}

/** agentPath is an agent's screen, or one of its tabs. */
export function agentPath(id, tab) {
  return `/agents/${encodeURIComponent(id)}` + (tab ? `/${tab}` : "");
}

/** squadPath is a squad's screen. */
export function squadPath(id) {
  return `/squads/${encodeURIComponent(id)}`;
}

/** connectorPath is a connector's screen. */
export function connectorPath(id) {
  return `/connectors/${encodeURIComponent(id)}`;
}

/** skillPath is a skill's screen. */
export function skillPath(id) {
  return `/skills/${encodeURIComponent(id)}`;
}

/** workspacePath is a workspace's screen, or one of its tabs. */
export function workspacePath(id, tab) {
  return `/workspaces/${encodeURIComponent(id)}` + (tab ? `/${tab}` : "");
}

/** sshHost is what ssh calls a workspace, before .keera: its name, or its
 *  id when the name has what ssh refuses in a host name, such as spaces. */
export function sshHost(w) {
  return /^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(w.name || "") ? w.name : w.id;
}

/** EXPERIENCES are what a workspace opens in the browser. */
export const EXPERIENCES = {
  terminal: { name: "Terminal", icon: icons.workspace, what: "Pi, the coding agent, in a terminal in your browser." },
  vscode: { name: "VS Code", icon: icons.code, what: "VS Code in your browser, with the Cline coding agent." },
};

/** section is a titled part of a tab: its title, an action beside it, such
 *  as a button for those who may change it, and what it holds. */
export function section(title, action, ...body) {
  return h("div", { class: "stack", style: { gap: "12px" } }, sectionHead(title, action, { margin: "0" }), ...body);
}

/** listSection is a section of items in a card, or what empty, a title and
 *  a body, says when it has none. after goes below, such as a hint. */
export function listSection(title, action, items, empty, ...after) {
  return section(
    title,
    action,
    items.length ? h("div", { class: "card" }, h("div", { class: "mini-list" }, items)) : emptyCard(...empty),
    ...after,
  );
}

/** listItem is one row of a listSection: a name, a line on what it is, and
 *  on the right its state and actions. */
export function listItem(name, what, ...end) {
  return h(
    "div",
    { class: "mini-row" },
    h(
      "div",
      { class: "stack", style: { minWidth: "0" } },
      h("span", { class: "mini-title" }, name),
      h("span", { class: "faint small" }, what),
    ),
    h("div", { class: "row-tight" }, end),
  );
}

/** addButton opens a section's form to add to it, such as more skills. */
export function addButton(label, onClick) {
  return h("button", { class: "btn", onClick }, icon(icons.plus), label);
}

/** removeButton removes name from machine, an agent or a workspace, once
 *  the person agrees. effect says what that changes. */
export function removeButton(ctx, machine, name, effect, remove) {
  return iconButton(
    icons.trash,
    "Remove",
    () =>
      confirm({
        title: `Remove ${name} from ${machine.name}?`,
        body: effect,
        confirmLabel: "Remove",
        danger: true,
        onConfirm: remove,
        done: "Removed",
        ctx,
      }),
    { danger: true, label: `Remove ${name}` },
  );
}

/** addModal offers choices, each { name, label, hint }, to tick and add.
 *  add(names) saves those ticked. none is the empty state's title and
 *  body, for when there is nothing left to add. */
export function addModal(ctx, { title, choices, none, add, done = "Added" }) {
  const rows = choices.map((c) => ({ name: c.name, ...checkRow(c.label, c.hint, false) }));
  formModal({
    title,
    wide: true,
    body: h(
      "form",
      {},
      rows.length
        ? h(
            "div",
            { class: "stack" },
            rows.map((x) => x.el),
          )
        : empty(...none),
    ),
    submitLabel: "Add",
    done,
    ctx,
    submit: () => {
      const names = ticked(rows);
      if (!names.length) throw { message: "Tick at least one to add." };
      return add(names);
    },
  });
}

/** sections is a tab of several sections, set apart. */
export function sections(...parts) {
  return h("div", { class: "stack", style: { gap: "28px" } }, ...parts);
}

/** detailTabs is a screen's tab strip and the panel under it. Each item is
 *  { value, label, count, view, tools, aliases }, and view(ctx, subject)
 *  builds its panel. tools(ctx), if given, are controls beside the tabs while
 *  that tab is open, such as a time range. aliases name tabs it took over, so
 *  old links still open it. The first tab is the default.
 *  ctx.showTab, given to the views, opens another. */
export function detailTabs(ctx, items, pathOf, subject) {
  const named = items.find((t) => t.value === ctx.sub || (t.aliases || []).includes(ctx.sub));
  let current = named ? named.value : items[0].value;

  // Each tab may leave something running, such as the log stream.
  const teardown = [];
  const endTab = () => {
    for (const fn of teardown.splice(0)) fn();
  };
  ctx.onTeardown(endTab);
  const tabCtx = { ...ctx, onTeardown: (fn) => teardown.push(fn) };

  const panel = h("div", { class: "grid" });
  const tools = h("div", { class: "tab-tools" });
  async function show(tab) {
    endTab();
    current = tab;
    const item = items.find((t) => t.value === tab);
    replace(tools, item.tools ? item.tools(tabCtx) : null);
    // The URL names the tab, so a reload or a shared link opens it.
    const path = pathOf(tab === items[0].value ? "" : tab);
    if (location.pathname !== path) history.replaceState({}, "", path);
    replace(panel, loading("160px"));
    try {
      const body = await item.view(tabCtx, subject);
      if (current === tab && ctx.current()) replace(panel, body);
    } catch (err) {
      if (current === tab) replace(panel, banner("bad", err.message));
    }
  }
  const strip = tabs(items, current, show);
  tabCtx.showTab = (tab) => {
    strip.select(tab);
    show(tab);
  };
  show(current);
  // The tools share the tabs' row while they fit, and wrap under it if not.
  return { strip: h("div", { class: "tab-row" }, strip, tools), panel };
}

/** taskPath is a task's screen. */
export function taskPath(id) {
  return `/tasks/${encodeURIComponent(id)}`;
}

/** AGENT_STATES maps each state to its label and pill tone. */
export const AGENT_STATES = {
  running: ["Running", "good"],
  starting: ["Starting", "accent"],
  // Idle machines sleep: nothing is wrong, so it is not a warning.
  suspended: ["Asleep", ""],
  stopped: ["Stopped", ""],
  failed: ["Failed", "bad"],
};

/** agentStatePill is a machine's state, with what its driver said about it
 *  on hover. */
export function agentStatePill(state, detail) {
  const [label, tone] = AGENT_STATES[state] || [state || "Unknown", ""];
  const el = pill(label, tone, { dot: true });
  el.title = detail || (state === "suspended" ? "It wakes when it is next needed." : "");
  if (!el.title) el.removeAttribute("title");
  return el;
}

/** workspaceState is a workspace's state as the panel shows it: one that is
 *  turned off is stopped, whatever its machine still does. */
export function workspaceState(w) {
  return w.enabled === false ? "stopped" : w.state;
}

/** stateNote is the driver's detail as text beside the pill, only when it
 *  tells something to act on: why a machine failed, or why it is slow to
 *  start. Otherwise the pill's tooltip has it. "starting" is what the
 *  drivers say while all is well (internal/runtime). */
export function stateNote(state, detail) {
  const worth = state === "failed" || (state === "starting" && detail !== "starting");
  if (!detail || !worth) return null;
  return h("span", { class: "faint small", style: { alignSelf: "center" } }, detail);
}

/** isUp reports whether an agent's machine runs or is on its way. */
export function isUp(state) {
  return state === "running" || state === "starting";
}

export const TASK_STATES = {
  queued: ["Queued", ""],
  running: ["Running", "accent"],
  succeeded: ["Finished", "good"],
  failed: ["Failed", "bad"],
  cancelled: ["Cancelled", ""],
};

export function taskStatePill(state) {
  const [label, tone] = TASK_STATES[state] || [state || "Unknown", ""];
  return pill(label, tone);
}

/** isLive reports whether a task may still change. */
export function isLive(state) {
  return state === "queued" || state === "running";
}

/** SOURCES are where a task comes from. A task given in the panel is
 *  "manual". */
export const SOURCES = {
  chat: { label: "Chat", icon: icons.chat },
  schedule: { label: "Schedule", icon: icons.schedules },
  // The API still calls a squad's board this source "board".
  board: { label: "Squad", icon: icons.squads },
  file: { label: "File", icon: icons.file },
  mail: { label: "Email", icon: icons.send },
  // By a person: in the panel, the CLI or the API.
  manual: { label: "By hand", icon: icons.person },
};

/** sourceCell names where a task came from, such as "Slack #sales". */
export function sourceCell(task) {
  const s = SOURCES[task.source] || { label: task.source || "-", icon: icons.tasks };
  return h(
    "span",
    { class: "source", title: s.label },
    icon(s.icon),
    h("span", { class: "nowrap" }, task.origin_label || s.label),
  );
}

/** took is how long a task ran, or how long it has been running. */
export function took(task, now = Date.now()) {
  if (!task.started_at) return "";
  const end = task.finished_at ? new Date(task.finished_at).getTime() : now;
  return duration(end - new Date(task.started_at).getTime());
}

/** firstLine shortens a prompt to a title. */
export function firstLine(text, max = 80) {
  const line =
    String(text || "")
      .split("\n")
      .find((l) => l.trim()) || "";
  const t = line.trim();
  return t.length > max ? t.slice(0, max - 1).trimEnd() + "…" : t;
}

/** shellArg quotes a value for a shell command, so a name with spaces stays
 *  one argument. Plain names stay as they are, to keep commands readable. */
export function shellArg(value) {
  const s = String(value);
  if (/^[A-Za-z0-9._\/:@%+=,-]+$/.test(s)) return s;
  return "'" + s.replaceAll("'", `'\\''`) + "'";
}

/** kindLabel names a connector kind as /connection-kinds does, or by its id
 *  while that has not answered. */
export function kindLabel(kind, kinds) {
  const d = (kinds || []).find((k) => k.kind === kind);
  return (d && d.label) || kind;
}

/** BUILTINS are the tools every agent may be given, each in one line. */
export const BUILTINS = {
  memory: ["Memory", "Remembers notes between tasks."],
  files: ["Files", "Reads and writes its own files."],
  shell: ["Shell", "Runs commands in its own machine."],
  web: ["Web", "Reads web pages."],
};

/** ACCESS is who may give an agent work. */
export const ACCESS = {
  owner: "Only its owner",
  org: "Everyone in the organisation",
  people: "Only the people listed",
};

/** MODES are what an agent does with a connector. */
export const MODES = {
  chat: ["Chat", "Answers messages in the chat."],
  watch: ["Watch", "Each new file in the folder becomes a task."],
  files: ["Files", "May read and write files in the folder."],
  repo: ["Repository", "May clone it, push keera/ branches and open pull requests."],
  read: ["Read", "May look things up, never change them."],
  write: ["Read and write", "May look things up and make changes."],
  inbox: ["New mail", "Each new email in the inbox becomes a task. May read, answer and file mail."],
};

/** gives says in a few words what a connector kind gives agents. */
export function gives(kind) {
  if (kind.api) return `${(kind.tools || []).length} tools`;
  if (kind.code) return "Repositories";
  if (kind.chat && kind.files) return "Chats, folders";
  return kind.files ? "Folders" : "Chats";
}

/** TIERS name the isolation tiers a deployment may offer. */
const TIERS = {
  standard: "Standard",
  isolated: "Isolated",
  vm: "VM",
};

/** byteSize reads a size as people write it, such as "4 GB" or "512mb", as
 *  the server and Kubernetes want it: 4Gi, 512Mi. One already so stays. */
export function byteSize(text) {
  const s = String(text).trim();
  const m = /^(\d+(?:\.\d+)?)\s*([kmgt])(i?b?)$/i.exec(s);
  if (!m) return s;
  const [, n, unit, rest] = m;
  // A bare small m is Kubernetes' thousandth, not megabytes.
  if (unit === "m" && !rest) return s;
  return n + (unit.toLowerCase() === "k" ? "Ki" : unit.toUpperCase() + "i");
}

/** machineFold is the Machine section of an agent's or a workspace's form.
 *  hints says what its memory and disk are for, and whether the disk is
 *  fixed, as once the machine exists. Empty sizes show the default. value()
 *  is the class to send. cost says what an hour of it costs, for beside the
 *  form's buttons; null on a deployment that bills no machines. */
export function machineFold(me, cls, hints) {
  const defaults = me.machine_default;
  const tiers = (me.runtime && me.runtime.tiers) || ["standard"];
  // Tiers come weakest first. A new machine gets the strongest, as the server
  // gives it, since an agent runs code a model wrote.
  const chosen = cls.isolation || tiers[tiers.length - 1];
  // A tier taken away since keeps showing, so saving does not change it
  // unasked.
  const stale = cls.isolation && !tiers.includes(cls.isolation);
  const isolation = h(
    "select",
    { class: "select" },
    tiers.map((t) => h("option", { value: t, selected: t === chosen }, TIERS[t] || t)),
    stale
      ? h(
          "option",
          { value: cls.isolation, selected: true },
          `${TIERS[cls.isolation] || cls.isolation} (not offered here)`,
        )
      : null,
  );
  const cpu = h("input", { class: "input", value: cls.cpu || "", placeholder: defaults.cpu, inputmode: "decimal" });
  const memory = h("input", { class: "input", value: cls.memory || "", placeholder: defaults.memory });
  const disk = h("input", {
    class: "input",
    value: cls.disk || "",
    placeholder: defaults.disk,
    readonly: Boolean(hints.diskFixed),
  });
  // With nothing to choose, the field only takes room. Its value still goes.
  const isolationField = field("Isolation", isolation, "How strongly its machine is kept apart from others.");
  isolationField.hidden = tiers.length === 1 && !stale;
  const el = fold(
    "Machine",
    isolationField,
    h("div", { class: "field-row" }, field("CPU cores", cpu), field("Memory", memory, hints.memory)),
    field("Disk", disk, hints.disk),
    h("div", { class: "hint" }, "Leave a size empty to use the default."),
  );
  const value = () => ({
    isolation: isolation.value,
    cpu: cpu.value.trim(),
    memory: byteSize(memory.value),
    disk: byteSize(disk.value),
  });
  let cost = null;
  if (me.billing) {
    cost = h("span", {
      class: "muted",
      style: { alignSelf: "center", fontSize: "13px" },
      title: "CPU, memory and disk while it runs. The disk costs even when stopped.",
      "aria-live": "polite",
    });
    const estimate = () => {
      const micros = hourCost(me.prices, defaults, value());
      // A size that is not one has no price. Saving says what is wrong.
      replace(
        cost,
        micros !== null && [
          "About ",
          h("strong", { style: { color: "var(--text)", fontWeight: 650 } }, money(micros)),
          " per hour running",
        ],
      );
    };
    for (const input of [cpu, memory, disk]) input.addEventListener("input", estimate);
    estimate();
  }
  return { el, value, cost };
}

/** machineText says in one line what a machine has, such as "Standard
 *  container · 2 CPU · 2Gi · 10Gi disk". A size left empty is left out. */
export function machineText(cls = {}) {
  return [
    TIERS[cls.isolation] || cls.isolation,
    cls.cpu && `${cls.cpu} CPU`,
    cls.memory,
    cls.disk && `${cls.disk} disk`,
  ]
    .filter(Boolean)
    .join(" · ");
}

/** callsTools says whether a catalogue model calls tools, which agents and
 *  coding agents need. A gateway too old to say sends no capabilities; its
 *  models are taken to. */
export function callsTools(m) {
  return !Array.isArray(m.capabilities) || m.capabilities.includes("tools");
}

/** fillModels lists the models a project allows in select, grouped by
 *  kind. Those that call no tools show greyed out. saved is the one already
 *  chosen: taken away or greyed out since, it keeps showing, so saving does
 *  not change it unasked. */
export function fillModels(select, models, saved) {
  const keep = select.value || saved;
  const usable = (m) => callsTools(m) || m.alias === saved;
  const group = (kind, label) => {
    const items = models.filter((m) => m.kind === kind);
    return items.length
      ? h(
          "optgroup",
          { label },
          items.map((m) => {
            const ok = usable(m);
            return h(
              "option",
              { value: m.alias, selected: ok && m.alias === keep, disabled: !ok },
              callsTools(m) ? m.alias : `${m.alias} (no tool calling)`,
            );
          }),
        )
      : null;
  };
  const none = !models.length
    ? "No model is allowed in this project"
    : !models.some(usable)
      ? "No model in this project calls tools"
      : null;
  replace(
    select,
    none ? h("option", { value: "" }, none) : null,
    saved && keep === saved && !models.some((m) => m.alias === keep)
      ? h("option", { value: keep, selected: true }, `${keep} (no longer allowed)`)
      : null,
    group("model", "Models"),
    group("router", "Routers"),
  );
}

/** projectOwnerRows is the project and owner choices of an agent's or a
 *  workspace's form, each only when there is a choice, set two to a row with
 *  the model field. Choosing a project loads its catalog and hands it to
 *  onCatalog. hints holds the owner's and the model's hints. */
export function projectOwnerRows({ me, catalog, members, projectID, model, hints, onCatalog }) {
  const projects = catalog.projects || [];
  const project = projects.length
    ? h(
        "select",
        {
          class: "select",
          onChange: async (e) => {
            const select = e.target;
            select.disabled = true;
            try {
              onCatalog(await api.catalog(select.value));
            } catch (err) {
              toast(err.message, "bad");
            } finally {
              select.disabled = false;
            }
          },
        },
        projects.map((p) => h("option", { value: p.id, selected: p.id === (projectID || catalog.project_id) }, p.name)),
      )
    : null;

  const people = (members && members.data) || [];
  const owner =
    people.length > 1
      ? h(
          "select",
          { class: "select" },
          people.map((m) =>
            h("option", { value: m.id, selected: m.id === me.user_id }, m.name ? `${m.name} (${m.email})` : m.email),
          ),
        )
      : null;

  // Two to a row, in this order, whichever there are.
  const placed = [
    project && field("Project", project, "Decides which models it may use and whose budget it spends."),
    owner && field("Owner", owner, hints.owner),
    field("Model", model, hints.model),
  ].filter(Boolean);
  const rows = [];
  for (let i = 0; i < placed.length; i += 2) {
    const pair = placed.slice(i, i + 2);
    rows.push(pair.length > 1 ? h("div", { class: "field-row" }, pair) : pair[0]);
  }
  return { project, owner, rows };
}

/** loadMachine fetches the agent or workspace a detail screen shows, with
 *  fetch, or returns null when it is not there. While its machine starts, it
 *  is watched, and the screen reloads once it is no longer starting, unless
 *  that would throw away changes typed into its settings: saving them
 *  reloads it anyway. */
export async function loadMachine(ctx, fetch) {
  const item = await found(fetch(ctx.param));
  if (!item) return null;
  if (item.state === "starting") {
    every(ctx, 4000, async () => {
      const fresh = await fetch(item.id);
      if (fresh.state !== "starting" && !document.querySelector("form[data-changed]")) ctx.reload();
    });
  }
  return item;
}

/** settingsCard is a detail screen's Settings form. save stores it and
 *  returns what the toast says; an error shows above the form. Enter in a
 *  field saves, as in the dialogs. lead, if any, goes left of the button. */
export function settingsCard(ctx, form, save, lead) {
  const err = h("div");
  const button = busyButton({ class: "btn btn-primary" }, "Save changes", async () => {
    replace(err);
    let said;
    try {
      said = await save();
    } catch (ex) {
      replace(err, banner("bad", ex.message || "That did not work."));
      // The form can be long, and its top far from the button.
      err.scrollIntoView?.({ block: "nearest", behavior: "smooth" });
      return;
    }
    toast(said, "good");
    ctx.reload();
  });
  // Marked, so a screen that reloads on its own leaves the form alone.
  const changed = () => (form.dataset.changed = "");
  form.addEventListener("input", changed);
  form.addEventListener("change", changed);
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    button.click();
  });
  return h(
    "div",
    { class: "card" },
    h(
      "div",
      { class: "card-body" },
      err,
      form,
      h("div", { class: "row", style: { marginTop: "16px" } }, lead, h("div", { class: "spacer" }), button),
    ),
  );
}

/** taskTotal counts an overview's tasks; cancelled ones are not counted. */
export function taskTotal(tasks) {
  return (tasks.queued || 0) + (tasks.running || 0) + (tasks.succeeded || 0) + (tasks.failed || 0);
}

/** tasksCard is tasks over time, with the share that failed, as on the
 *  dashboard. */
export function tasksCard({ tasks = {}, series, bucket }) {
  const total = taskTotal(tasks);
  const failRate = total ? (tasks.failed / total) * 100 : 0;
  return card("Tasks", areaChart(series, { bucket }), {
    tools:
      tasks.failed > 0
        ? pill(`${num(tasks.failed)} failed (${failRate.toFixed(1)}%)`, "bad", { dot: true })
        : pill("No failures", "good", { dot: true }),
  });
}
