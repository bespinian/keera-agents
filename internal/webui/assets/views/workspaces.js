// Workspaces: machines of one's own to work in, with a coding agent. Each
// person sees their own; an administrator can see everyone's. People reach
// them with the keera command line, which also sets up SSH.

import { api } from "../api.js";
import {
  h,
  table,
  rowLink,
  field,
  formModal,
  listHead,
  stamp,
  fail,
  dash,
  icon,
  icons,
  plural,
  toast,
  isAdmin,
  sectionHead,
  iconButton,
  confirm,
  modeTiles,
} from "../ui.js";
import {
  agentStatePill,
  workspacePath,
  workspaceState,
  stateNote,
  machineFold,
  fillModels,
  projectOwnerRows,
  EXPERIENCES,
  shellArg,
  sshHost,
} from "../common.js";
import { noRuntime } from "./agents.js";
import { codeBlock } from "../markdown.js";

export async function workspacesView(ctx) {
  const all = isAdmin(ctx) && new URLSearchParams(location.search).get("all") === "1";
  const [list, keys] = await Promise.all([api.workspaces(all), api.sshKeys()]);
  const workspaces = list.data || [];
  ctx.setSubtitle(`${workspaces.length} ${plural(workspaces.length, "workspace")}`);

  return h(
    "div",
    { class: "grid" },
    listHead(null, null, { label: "Create workspace", onClick: () => openNewWorkspace(ctx) }),
    noRuntime(ctx.state.me),
    workspaceTable(ctx, workspaces, all),
    sshKeysCard(ctx, keys.data || []),
  );
}

function workspaceTable(ctx, workspaces, all) {
  return table(
    [
      {
        label: "Name",
        cell: (w) =>
          h(
            "div",
            { class: "row" },
            h("span", { class: "tile-mark tile-mark-sm" }, icon(EXPERIENCES[w.experience]?.icon || icons.workspace)),
            h(
              "div",
              { class: "stack" },
              rowLink(ctx, workspacePath(w.id), w.name),
              h("span", { class: "faint small" }, w.model),
              w.description ? h("div", { class: "faint small clamp-2" }, w.description) : null,
            ),
          ),
        sortKey: (w) => w.name,
      },
      {
        label: "Opens in",
        shrink: true,
        cell: (w) => h("span", { class: "muted" }, EXPERIENCES[w.experience]?.name || w.experience),
        sortKey: (w) => w.experience,
      },
      {
        label: "State",
        shrink: true,
        cell: (w) =>
          h(
            "div",
            { class: "stack" },
            h("div", { class: "row-tight" }, agentStatePill(workspaceState(w), w.state_detail)),
            stateNote(workspaceState(w), w.state_detail),
          ),
        sortKey: workspaceState,
      },
      all
        ? {
            label: "Owner",
            shrink: true,
            cell: (w) => h("span", { class: "muted", title: w.owner_email }, w.owner_name || w.owner_email),
            sortKey: (w) => w.owner_name || w.owner_email,
          }
        : null,
      {
        label: "Last active",
        shrink: true,
        num: true,
        cell: (w) => (w.last_active_at ? stamp(w.last_active_at) : dash()),
        sortKey: (w) => w.last_active_at || "",
        sortDir: "desc",
      },
    ].filter(Boolean),
    workspaces,
    {
      ctx,
      open: (w) => workspacePath(w.id),
      sortBy: "Name",
      rowClass: (w) => (w.enabled === false ? "row-faint" : ""),
      emptyTitle: all ? "No workspaces in the organisation" : "No workspaces yet",
      emptyBody: all
        ? null
        : "A workspace is a machine of your own to work in, with a coding agent that uses your models " +
          "and the connectors you give it. Open it in your browser or over SSH.",
      // Another list, fetched again, as the control plane sends only one's
      // own unless asked.
      toggles: isAdmin(ctx)
        ? [
            {
              label: "Show everyone's",
              on: all,
              onChange: (v) => ctx.navigate("/workspaces" + (v ? "?all=1" : "")),
            },
          ]
        : [],
    },
  );
}

/** openNewWorkspace asks for a new workspace and opens it once created. */
async function openNewWorkspace(ctx) {
  let form;
  try {
    form = await workspaceForm(ctx, null);
  } catch (err) {
    toast(err.message, "bad");
    return;
  }
  formModal({
    title: "Create workspace",
    subtitle: "A machine with a coding agent. Only its owner can get in.",
    wide: true,
    body: form.el,
    submitLabel: "Create workspace",
    lead: form.cost && (() => form.cost),
    submit: () => api.createWorkspace(form.values()),
    done: (w) => {
      ctx.navigate(workspacePath(w.id));
      return `${w.name} created`;
    },
  });
  form.first.focus();
}

/** workspaceForm is a workspace's settings, for a new one or an existing one.
 *  values() returns the body to send, or throws after focusing the field at
 *  fault. */
export async function workspaceForm(ctx, workspace) {
  const me = ctx.state.me;
  const w = workspace || { experience: "" };
  // An administrator may create a workspace for someone else. Without the
  // list, the form still works: the workspace is theirs.
  const [cat, members] = await Promise.all([
    api.catalog(w.project_id || ""),
    !workspace && me.can_admin ? api.members().catch(() => null) : null,
  ]);
  let catalog = cat;

  const name = h("input", { class: "input", value: w.name || "", maxlength: "60" });
  // The placeholder names what it opens in, such as My VS Code.
  const namePlaceholder = (exp) => (name.placeholder = EXPERIENCES[exp] ? `My ${EXPERIENCES[exp].name}` : "");
  namePlaceholder(w.experience);
  const description = h("input", {
    class: "input",
    value: w.description || "",
    placeholder: "The payments API",
  });

  // A new workspace asks first what it opens in, as the gateway asks a new
  // step's kind, and shows the rest once chosen.
  const rest = h("div", { hidden: !workspace, style: { marginTop: workspace ? "" : "14px" } });
  let experience = w.experience;
  const tiles = modeTiles(
    Object.entries(EXPERIENCES).map(([value, e]) => ({ value, ...e })),
    experience || null,
    (value) => {
      experience = value;
      namePlaceholder(value);
      if (!rest.hidden) return;
      rest.hidden = false;
      name.focus();
    },
  );
  if (experience) tiles.choose(experience);

  const model = h("select", { class: "select" });
  const listModels = () => fillModels(model, catalog.models || [], workspace && workspace.model);
  listModels();

  // Only administrators get the projects, as only they choose one.
  const { project, owner, rows } = projectOwnerRows({
    me,
    catalog,
    members,
    projectID: w.project_id,
    model,
    hints: {
      owner: "Only they can get in. It spends in their name.",
      model: "The one the coding agent starts with. You can pick any other your key may use in it.",
    },
    onCatalog: (c) => {
      catalog = c;
      listModels();
    },
  });

  const machine = machineFold(ctx.state.me, w.class || {}, {
    memory: "Such as 2 GB or 8 GB.",
    disk: "Your files and what you install. Fixed once the workspace exists.",
    diskFixed: Boolean(workspace),
  });

  rest.append(
    field("Name", name, "Unique among your workspaces. The keera command line finds it by this name."),
    field("Description", description, "Optional. What you work on in it."),
    ...rows,
    machine.el,
  );

  const el = workspace
    ? h(
        "form",
        {},
        field(
          "Opens in",
          [tiles.tiles, tiles.chosenRow],
          "Changing it restarts the machine. Your files stay.",
        ),
        rest,
      )
    : h("form", {}, tiles.tiles, tiles.chosenRow, rest);

  function values() {
    // Before the name, which stays hidden until this is chosen.
    if (!experience) fail(tiles.tiles.firstChild, "Choose the terminal or VS Code.");
    const n = name.value.trim();
    if (!n) fail(name, "Give the workspace a name.");
    const body = {
      name: n,
      description: description.value.trim(),
      experience,
      class: machine.value(),
    };
    if (model.value) body.model = model.value;
    if (project) body.project_id = project.value;
    if (owner) body.owner_id = owner.value;
    return body;
  }

  return { el, values, first: tiles.tiles.firstChild, cost: machine.cost };
}

// ------------------------------------------------------------ SSH keys

function sshKeysCard(ctx, keys) {
  const add = h("button", { class: "btn btn-primary", onClick: () => addSSHKey(ctx) }, icon(icons.plus), "Add key");
  return h(
    "div",
    { class: "stack", style: { gap: "12px" } },
    sectionHead("Your SSH keys", add, { margin: "0" }),
    table(
      [
        { label: "Name", cell: (k) => h("strong", {}, k.name || "Key") },
        { label: "Fingerprint", cell: (k) => h("span", { class: "mono muted small" }, k.fingerprint) },
        { label: "Added", shrink: true, num: true, cell: (k) => stamp(k.created_at) },
        {
          label: "",
          shrink: true,
          cell: (k) =>
            iconButton(
              icons.trash,
              "Remove this key",
              () =>
                confirm({
                  title: `Remove ${k.name || "this key"}?`,
                  body: "Within a few minutes, it no longer lets you into your workspaces.",
                  confirmLabel: "Remove key",
                  danger: true,
                  onConfirm: () => api.deleteSSHKey(k.id),
                  done: "Key removed",
                  ctx,
                }),
              { danger: true, label: `Remove ${k.name || k.fingerprint}` },
            ),
        },
      ],
      keys,
      {
        emptyTitle: "No keys yet",
        emptyBody: h(
          "span",
          {},
          "Your keys let you into your workspaces over SSH. ",
          h("code", {}, "keera workspace configure-ssh"),
          " adds this computer's key for you.",
        ),
      },
    ),
  );
}

function addSSHKey(ctx) {
  const key = h("textarea", {
    class: "input mono",
    rows: 4,
    spellcheck: "false",
    placeholder: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA... ada@laptop",
  });
  const name = h("input", { class: "input", placeholder: "Laptop" });
  formModal({
    title: "Add an SSH key",
    body: h(
      "form",
      {},
      field("Public key", key, "The line in a .pub file, such as ~/.ssh/id_ed25519.pub. Never the private key."),
      field("Name", name, "Optional. Which computer it is on."),
    ),
    submitLabel: "Add key",
    done: "Key added",
    ctx,
    submit: () => {
      const value = key.value.trim();
      if (!value) fail(key, "Paste the public key.");
      if (value.includes("PRIVATE KEY")) fail(key, "That is a private key. Paste the .pub file's line instead.");
      return api.addSSHKey({ public_key: value, name: name.value.trim() });
    },
  });
}

/** connectSteps says how to reach a workspace from a terminal. */
export function connectSteps(w) {
  const name = shellArg(w.name);
  const step = (title, command, hint) =>
    h(
      "div",
      { class: "stack", style: { gap: "4px" } },
      h("strong", {}, title),
      codeBlock(command, "sh"),
      hint ? h("div", { class: "faint small" }, hint) : null,
    );
  return h(
    "div",
    { class: "stack md", style: { gap: "14px" } },
    h(
      "div",
      { class: "muted" },
      "These commands need the keera command line, signed in. ",
      h(
        "a",
        { href: "https://docs.keera.ch/use/sign-in/#in-the-terminal", target: "_blank", rel: "noopener" },
        "How to install it",
      ),
    ),
    step(
      "Open it in your browser",
      `keera workspace open ${name}`,
      `It serves ${EXPERIENCES[w.experience]?.name || "the workspace"} on this computer until you stop it.`,
    ),
    step(
      "Sign in over SSH",
      `keera workspace configure-ssh\nssh ${sshHost(w)}.keera`,
      "Once per computer, then any time.",
    ),
    step("Reach a port in it", `keera workspace forward ${name} 3000`, "Such as a dev server you started there."),
  );
}
