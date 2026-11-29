// Skills: instructions for one kind of work, in the Agent Skills format. They
// belong to the organisation and are given to agents and workspaces, which
// read one when a task needs it.

import { api } from "../api.js";
import {
  h,
  icon,
  icons,
  iconButton,
  formModal,
  modal,
  table,
  rowLink,
  checkRow,
  gone,
  detailHead,
  fail,
  confirm,
  field,
  listHead,
  card,
  fact,
  pill,
  stamp,
  date,
  avatarOf,
  empty,
  miniRow,
  sectionHead,
  banner,
  plural,
} from "../ui.js";
import { skillPath, agentPath, workspacePath } from "../common.js";
import { render } from "../markdown.js";

const DOCS = "https://docs.keera.ch/use/skills";

// More than the server takes, so it is not read and sent for nothing.
const MAX_UPLOAD = 1536 * 1024;

/** givenTo counts what a skill is given to. */
const givenTo = (n) => `${n} ${plural(n, "agent or workspace", "agents and workspaces")}`;

export async function skillsView(ctx) {
  const skills = (await api.skills()).data || [];
  ctx.setSubtitle(`${skills.length} ${plural(skills.length, "skill")}`);
  return h(
    "div",
    { class: "grid" },
    listHead(null, h("button", { class: "btn", onClick: () => uploadSkill(ctx) }, "Upload"), {
      label: "New skill",
      onClick: () => skillForm(ctx),
    }),
    table(
      [
        {
          label: "Name",
          cell: (k) =>
            h(
              "div",
              { class: "stack" },
              rowLink(ctx, skillPath(k.id), k.name),
              h("div", { class: "faint small clamp-2" }, k.description),
            ),
          sortKey: (k) => k.name,
        },
        {
          label: "Given to",
          shrink: true,
          cell: (k) => (k.used_by ? givenTo(k.used_by) : h("span", { class: "faint" }, "None yet")),
          sortKey: (k) => k.used_by,
        },
        {
          label: "Changed",
          shrink: true,
          cell: (k) => stamp(k.updated_at, { cls: "nowrap" }),
          sortKey: (k) => k.updated_at,
        },
      ],
      skills,
      {
        ctx,
        open: (k) => skillPath(k.id),
        search: (k) => `${k.name} ${k.description}`,
        searchLabel: "skills",
        sortBy: "Name",
        emptyTitle: "No skill yet",
        emptyBody: h(
          "span",
          {},
          "A skill is instructions for one kind of work, such as writing offers. Give it to agents, " +
            "and they read it when a task needs it. Write one, or upload a SKILL.md or a zip. ",
          h("a", { href: DOCS, target: "_blank", rel: "noopener" }, "How skills work"),
        ),
      },
    ),
  );
}

/** skillForm creates a skill, or changes the one given. */
function skillForm(ctx, skill) {
  const name = h("input", {
    class: "input mono",
    value: skill?.name || "",
    placeholder: "write-offers",
    autocomplete: "off",
    spellcheck: "false",
  });
  const description = h(
    "textarea",
    {
      class: "input",
      rows: 3,
      placeholder: "Writes offers for customers, with our prices and terms. Use it when someone asks for an offer.",
    },
    skill?.description || "",
  );
  const body = h(
    "textarea",
    {
      class: "input mono",
      rows: 16,
      placeholder: "# Writing offers\n\n1. Ask for the customer's name and what they need.\n2. …",
    },
    skill?.body || "",
  );
  formModal({
    title: skill ? `Edit ${skill.name}` : "New skill",
    wide: true,
    body: h(
      "form",
      {},
      field(
        "Name",
        name,
        "Lowercase letters, digits and hyphens. Agents and coding agents know the skill by it.",
      ),
      field(
        "Description",
        description,
        "What it does and when to use it. Agents see only this until they need the skill, so be specific.",
      ),
      field("Instructions", body, "What the agent does, step by step, in Markdown. It reads them when a task needs them."),
    ),
    submitLabel: skill ? "Save" : "Create skill",
    done: (res) => `${res.name} ${skill ? "saved" : "created"}`,
    ctx: skill ? ctx : undefined,
    submit: async () => {
      const n = name.value.trim();
      if (!n) fail(name, "Give the skill a name.");
      if (!description.value.trim()) fail(description, "Describe what the skill does and when to use it.");
      if (!body.value.trim()) fail(body, "Write the skill's instructions.");
      const values = { name: n, description: description.value.trim(), body: body.value };
      if (skill) return api.updateSkill(skill.id, values);
      const created = await api.createSkill(values);
      ctx.navigate(skillPath(created.id));
      return created;
    },
  });
}

/** uploadSkill reads a SKILL.md or a zip of a skill's folder into a new
 *  skill, or into the one given in place of what it holds. */
function uploadSkill(ctx, skill) {
  const file = h("input", { type: "file", class: "input", accept: ".md,.zip,.skill,text/markdown,application/zip" });
  formModal({
    title: skill ? `Upload a new ${skill.name}` : "Upload a skill",
    body: h(
      "form",
      {},
      skill ? banner("info", "What you upload replaces the skill's name, description, instructions and files.") : null,
      field(
        "File",
        file,
        "A SKILL.md, or a zip of a skill's folder with its SKILL.md and other text files, " +
          "as Claude, pi and Cline use them. A .skill file from Claude is such a zip.",
      ),
    ),
    submitLabel: "Upload",
    done: (res) => `${res.name} ${skill ? "replaced" : "uploaded"}`,
    ctx: skill ? ctx : undefined,
    submit: async () => {
      const f = file.files[0];
      if (!f) fail(file, "Choose a file.");
      if (f.size > MAX_UPLOAD) fail(file, "That file is too large: a skill is at most 1 MB.");
      const parsed = await api.parseSkill(await base64(f));
      if (skill) return api.updateSkill(skill.id, parsed);
      try {
        const created = await api.createSkill(parsed);
        ctx.navigate(skillPath(created.id));
        return created;
      } catch (err) {
        if (err.code !== "name_taken") throw err;
        throw { message: `${err.message}. To replace it, open it and use Upload new version.` };
      }
    },
  });
}

/** base64 is a file's bytes as base64, which a JSON body carries. */
function base64(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result).replace(/^data:[^,]*,/, ""));
    reader.onerror = () => reject(new Error("The file could not be read."));
    reader.readAsDataURL(file);
  });
}

export async function skillView(ctx) {
  let skill;
  try {
    skill = await api.skill(ctx.param);
  } catch (err) {
    if (err.status === 404) {
      return gone(ctx, "/skills", "Skills", "No such skill", "It was deleted, or it belongs to another organisation.");
    }
    throw err;
  }
  ctx.setTitle(skill.name, skill.description, avatarOf(skill.name, { agent: true, glyph: icons.skills, large: true }));

  const controls = [];
  if (skill.can_edit) {
    controls.push(
      h("button", { class: "btn", onClick: () => skillForm(ctx, skill) }, "Edit"),
      h("button", { class: "btn", onClick: () => uploadSkill(ctx, skill) }, "Upload new version"),
    );
  }
  controls.push(
    h(
      "a",
      {
        class: "btn",
        href: api.skillDownloadURL(skill.id),
        download: `${skill.name}.zip`,
        title: "A zip of its folder, for Claude, pi or Cline",
      },
      "Download",
    ),
  );
  if (skill.can_edit) {
    controls.push(
      h(
        "button",
        {
          class: "btn btn-danger",
          onClick: () =>
            confirm({
              title: `Delete ${skill.name}?`,
              body: skill.used_by
                ? `It is given to ${givenTo(skill.used_by)}, which lose it. This cannot be undone.`
                : "This cannot be undone.",
              confirmLabel: "Delete skill",
              danger: true,
              onConfirm: () => api.deleteSkill(skill.id),
              done: () => {
                ctx.navigate("/skills");
                return `${skill.name} deleted`;
              },
            }),
        },
        "Delete",
      ),
    );
  }

  return h(
    "div",
    { class: "grid" },
    detailHead(
      ctx,
      ["/skills", "Skills"],
      [skill.can_edit ? null : pill(`Only ${skill.created_by} and administrators can change it`)],
      h("div", { class: "row-tight", style: { flexWrap: "wrap" } }, controls),
    ),
    h(
      "div",
      { class: "grid grid-2" },
      card("Instructions", render(skill.body), { style: { alignSelf: "start" } }),
      h(
        "div",
        { class: "grid", style: { alignSelf: "start" } },
        usersCard(ctx, skill),
        filesCard(ctx, skill),
        card(
          "Details",
          [
            fact("Created by", skill.created_by),
            fact("Created", date(skill.created_at)),
            fact("Changed by", skill.updated_by),
            fact("Changed", stamp(skill.updated_at)),
          ],
          { bodyClass: "card-body facts" },
        ),
      ),
    ),
  );
}

/** usersCard lists the agents and workspaces the skill is given to. Other
 *  members' workspaces are only counted: they are private. */
function usersCard(ctx, skill) {
  const users = skill.users || [];
  const hidden = skill.used_by - users.length;
  const rows = users.map((u) =>
    miniRow(
      ctx,
      u.kind === "workspace" ? workspacePath(u.id, "skills") : agentPath(u.id, "skills"),
      u.name,
      u.kind === "workspace" ? "Workspace" : "Agent",
    ),
  );
  return card(
    "Given to",
    [
      rows.length ? h("div", { class: "mini-list" }, rows) : null,
      hidden > 0
        ? h(
            "div",
            { class: "card-body faint small" },
            `And ${hidden} ${plural(hidden, "workspace")} of other members.`,
          )
        : null,
      !skill.used_by
        ? empty("Not given to any agent yet", "Give it to an agent on the agent's Skills tab.")
        : null,
    ],
    { bodyClass: null },
  );
}

/** filesCard lists the skill's other files, which its instructions refer
 *  to. Whoever may change the skill adds, edits and removes them. */
function filesCard(ctx, skill) {
  const files = skill.files || {};
  const paths = Object.keys(files).sort();
  const save = (next) => api.updateSkill(skill.id, { files: next });
  const rows = paths.map((p) =>
    h(
      "div",
      { class: "row", style: { padding: "8px 16px", borderTop: "1px solid var(--border)" } },
      h(
        "div",
        { class: "stack", style: { minWidth: "0", flex: "1" } },
        h("span", { class: "mono small" }, p),
        h("span", { class: "faint small" }, size(files[p])),
      ),
      iconButton(icons.eye, `View ${p}`, () => viewFile(p, files[p]), { quiet: true }),
      skill.can_edit
        ? [
            iconButton(icons.pencil, `Edit ${p}`, () => fileForm(ctx, skill, p), { quiet: true }),
            iconButton(
              icons.trash,
              `Remove ${p}`,
              () =>
                confirm({
                  title: `Remove ${p}?`,
                  body: "The skill's instructions may still refer to it.",
                  confirmLabel: "Remove file",
                  danger: true,
                  onConfirm: () => {
                    const next = { ...files };
                    delete next[p];
                    return save(next);
                  },
                  done: `${p} removed`,
                  ctx,
                }),
              { quiet: true, danger: true },
            ),
          ]
        : null,
    ),
  );
  return card(
    "Files",
    [
      rows.length
        ? h("div", {}, rows)
        : empty("No files", "A skill may refer to files, such as a price list, which agents read when they need them."),
    ],
    {
      bodyClass: null,
      more: skill.can_edit
        ? h("button", { class: "btn btn-sm", onClick: () => fileForm(ctx, skill) }, icon(icons.plus), "Add file")
        : null,
    },
  );
}

function size(text) {
  const n = new Blob([text]).size;
  return n < 1024 ? `${n} bytes` : `${(n / 1024).toFixed(1)} KB`;
}

function viewFile(path, content) {
  modal({ title: path, wide: true, body: h("pre", { class: "prompt-text mono" }, content) });
}

/** fileForm adds a file to the skill, or changes the one at path. */
function fileForm(ctx, skill, path) {
  const files = skill.files || {};
  const name = h("input", {
    class: "input mono",
    value: path || "",
    placeholder: "references/prices.md",
    autocomplete: "off",
    spellcheck: "false",
  });
  const content = h("textarea", { class: "input mono", rows: 16 }, path ? files[path] : "");
  formModal({
    title: path ? `Edit ${path}` : "Add a file",
    wide: true,
    body: h(
      "form",
      {},
      field("Path", name, "Where it is in the skill's folder. Refer to it by this path in the instructions."),
      field("Content", content, "Text only, such as Markdown, CSV or a script."),
    ),
    submitLabel: path ? "Save" : "Add file",
    done: () => `${name.value.trim()} saved`,
    ctx,
    submit: () => {
      const p = name.value.trim().replace(/^\.\//, "");
      if (!p) fail(name, "Give the file a path.");
      // Saving sends all the files, so a clash would overwrite one unseen.
      if (p !== path && p in files) fail(name, `The skill already has ${p}.`);
      const next = { ...files, [p]: content.value };
      if (path && p !== path) delete next[path];
      return api.updateSkill(skill.id, { files: next });
    },
  });
}

/** skillsTab is an agent's or a workspace's skills, and a way to choose
 *  them. */
export async function skillsTab(ctx, subject) {
  const workspace = subject.kind === "workspace";
  const given = subject.skills || [];
  const where = workspace
    ? "Its coding agent finds them in ~/.agents/skills, within a few minutes of a change."
    : "It sees each one's name and description, and reads a skill when a task needs it.";
  return h(
    "div",
    { class: "stack", style: { gap: "12px", maxWidth: "820px" } },
    sectionHead(
      `${given.length} ${plural(given.length, "skill")}`,
      subject.can_edit
        ? h(
            "button",
            { class: "btn btn-primary", onClick: () => chooseSkills(ctx, subject) },
            icon(icons.plus),
            "Choose skills",
          )
        : null,
      { margin: "0" },
    ),
    given.length
      ? h(
          "div",
          { class: "card" },
          h(
            "div",
            { class: "mini-list" },
            given.map((k) => miniRow(ctx, skillPath(k.id), k.name, h("span", { class: "clamp-2" }, k.description))),
          ),
        )
      : h(
          "div",
          { class: "card" },
          empty(
            "No skills yet",
            subject.can_edit
              ? "Give it skills from the organisation's, with Choose skills."
              : "Its owner or an administrator can give it skills.",
          ),
        ),
    h("div", { class: "hint" }, where),
  );
}

async function chooseSkills(ctx, subject) {
  const all = (await api.skills()).data || [];
  const chosen = new Set((subject.skills || []).map((k) => k.id));
  const rows = all.map(
    (k) =>
      checkRow(k.name, k.description, chosen.has(k.id), {
        onChange: (e) => (e.target.checked ? chosen.add(k.id) : chosen.delete(k.id)),
      }).el,
  );
  formModal({
    title: `Skills of ${subject.name}`,
    wide: true,
    body: h(
      "form",
      {},
      all.length
        ? h("div", { class: "stack" }, rows)
        : empty("The organisation has no skills yet", "Create one in Skills first."),
    ),
    submitLabel: "Save",
    done: "Skills saved",
    ctx,
    submit: () => {
      const ids = all.filter((k) => chosen.has(k.id)).map((k) => k.id);
      return subject.kind === "workspace"
        ? api.setWorkspaceSkills(subject.id, ids)
        : api.setAgentSkills(subject.id, ids);
    },
  });
}
