// An agent's or a workspace's Tools tab: all it may use. The built-in tools
// of its machine; services, through the organisation's connectors or the
// gateway's MCP servers; skills; and other models. A workspace's coding agent
// brings its own built-in tools and models, so it has only services and
// skills. Where an agent takes work is on its Triggers tab.

import { api } from "../api.js";
import { h, pill, icon, icons, field, formModal } from "../ui.js";
import { BUILTINS, sections, listSection, listItem, addButton, removeButton, addModal } from "../common.js";
import { loadConnectors, bindingsSection } from "./bindings.js";
import { skillsSection } from "./skills.js";

export async function toolsTab(ctx, subject) {
  const [connectors, catalog] = await Promise.all([
    loadConnectors(),
    // Without it, the MCP servers and models it has still show.
    api.catalog(subject.project_id || "").catch(() => null),
  ]);
  if (subject.kind === "workspace") {
    return sections(servicesSection(ctx, subject, connectors, catalog), skillsSection(ctx, subject));
  }
  return sections(
    builtinSection(ctx, subject),
    servicesSection(ctx, subject, connectors, catalog),
    skillsSection(ctx, subject),
    modelsSection(ctx, subject, catalog),
  );
}

function builtinSection(ctx, agent) {
  const names = ctx.state.me.builtins?.length ? ctx.state.me.builtins : Object.keys(BUILTINS);
  const on = agent.builtins || [];
  const left = names.filter((b) => !on.includes(b));
  const set = (builtins) => api.updateAgent(agent.id, { builtins });
  return listSection(
    "Built-in tools",
    agent.can_edit && left.length
      ? addButton("Add", () =>
          addModal(ctx, {
            title: `Add built-in tools to ${agent.name}`,
            choices: left.map((b) => {
              const [label, hint] = BUILTINS[b] || [b, ""];
              return { name: b, label, hint };
            }),
            add: (picked) => set([...on, ...picked]),
            done: "Added. It uses them from its next task.",
          }),
        )
      : null,
    on.map((b) => {
      const [label, what] = BUILTINS[b] || [b, ""];
      return listItem(
        label,
        what,
        agent.can_edit
          ? removeButton(ctx, agent, label, `${agent.name} can no longer use it from its next task.`, () =>
              set(on.filter((x) => x !== b)),
            )
          : null,
      );
    }),
    ["No built-in tools", "Tools of its own machine, such as its memory and its files."],
  );
}

/** servicesSection is what the agent reaches through connectors and, beside
 *  them, the gateway's MCP servers: to the person both are services it
 *  calls. */
function servicesSection(ctx, agent, connectors, catalog) {
  const refs = catalog?.mcp_servers || [];
  const allowed = refs.map((m) => m.alias);
  // null is every server the project allows, also those it adds later. A
  // new agent has none.
  const every = agent.mcp_servers == null;
  const servers = every ? allowed : agent.mcp_servers;
  const left = refs.filter((r) => !servers.includes(r.alias));

  const rows = servers.map((alias) => ({
    name: alias,
    sub: "Keera Gateway · MCP server",
    mark: icon(icons.connections),
    mode: pill("MCP"),
    modeName: "mcp",
    what: h(
      "span",
      { class: "faint" },
      !catalog || allowed.includes(alias)
        ? serverAbout(refs, alias)
        : "The project no longer allows it, so it cannot call it.",
    ),
    actions: agent.can_edit
      ? removeButton(
          ctx,
          agent,
          alias,
          `${agent.name} can no longer call its tools.` +
            (every ? " It keeps the others, but no longer gets new ones the project adds." : ""),
          () => api.updateMachine(agent, { mcp_servers: servers.filter((s) => s !== alias) }),
        )
      : null,
  }));

  // With all of them, there is nothing left to add.
  const canAdd = agent.can_edit && catalog && !every && refs.length;
  return bindingsSection(ctx, agent, connectors, {
    work: false,
    title: "Services",
    extra: rows,
    buttons: canAdd ? [addButton("MCP server", () => addServer(ctx, agent, left))] : [],
    note: !catalog
      ? null
      : !allowed.length
        ? agent.can_edit
          ? ["Its project allows no MCP servers yet. ", mcpDocs("Add one in Keera Gateway"), "."]
          : null
        : every
          ? "It may call every MCP server the project allows, also those added later."
          : null,
  });
}

/** serverAbout says what an MCP server of refs is for, as the gateway
 *  describes it. */
const serverAbout = (refs, alias) =>
  refs.find((r) => r.alias === alias)?.description || "It calls its tools through Keera Gateway.";

/** mcpDocs links to how MCP servers are added to Keera Gateway. */
const mcpDocs = (text) =>
  h("a", { href: "https://docs.keera.ch/manage/mcp/", target: "_blank", rel: "noopener" }, text);

/** ALL is the choice of every MCP server, also those added later. */
const ALL = "*";

/** addServer gives the agent one more of the project's MCP servers, left
 *  being those it lacks, or all of them. */
function addServer(ctx, agent, left) {
  const server = h(
    "select",
    { class: "select" },
    left.map((r) => h("option", { value: r.alias }, r.alias)),
    h("option", { value: ALL }, "All the project allows, also those added later"),
  );
  const hint = h("div", { class: "hint" });
  const sync = () => {
    hint.textContent =
      server.value === ALL
        ? "It may call every MCP server the project allows now, and any it adds later."
        : serverAbout(left, server.value);
  };
  server.addEventListener("change", sync);
  sync();
  formModal({
    title: `Add an MCP server to ${agent.name}`,
    body: h("form", {}, field("MCP server", server, hint)),
    submitLabel: "Add",
    done: "Added",
    ctx,
    submit: () =>
      api.updateMachine(agent, {
        mcp_servers: server.value === ALL ? null : [...agent.mcp_servers, server.value],
      }),
  });
}

const ASKS = "It may ask it questions, such as for a second opinion.";
const HEARS = "It turns recordings in its folders into text with it, such as for meeting minutes.";

/** otherModels are the models of catalog an agent may use as tools, each
 *  with its kind and what the agent does with it. */
function otherModels(catalog) {
  return [
    ...(catalog?.models || []).map((m) => ({ ...m, label: m.kind === "router" ? "Router" : "Chat model", does: ASKS })),
    ...(catalog?.transcription_models || []).map((m) => ({ ...m, label: "Transcription", does: HEARS })),
  ];
}

/** modelName is a model's display name with its alias, which agents and
 *  people call it by, or the alias alone. */
function modelName(m) {
  if (!m.display_name || m.display_name === m.alias) return m.alias;
  return [m.display_name, " ", h("span", { class: "mono faint small" }, m.alias)];
}

function modelsSection(ctx, agent, catalog) {
  const known = otherModels(catalog);
  const chosen = agent.models || [];
  const left = known.filter((m) => !chosen.includes(m.alias));
  const set = (models) => api.updateAgent(agent.id, { models });
  return listSection(
    "Other models",
    agent.can_edit && catalog && left.length
      ? addButton("Add", () =>
          addModal(ctx, {
            title: `Add other models to ${agent.name}`,
            choices: left.map((m) => ({
              name: m.alias,
              label: [modelName(m), " ", pill(m.label)],
              hint: m.description ? `${m.description} ${m.does}` : m.does,
            })),
            add: (picked) => set([...chosen, ...picked]),
            done: "Added. It uses them from its next task.",
          }),
        )
      : null,
    chosen.map((alias) => {
      const m = known.find((k) => k.alias === alias);
      const remove = agent.can_edit
        ? removeButton(
            ctx,
            agent,
            m?.display_name || alias,
            `${agent.name} can no longer use it from its next task.`,
            () => set(chosen.filter((x) => x !== alias)),
          )
        : null;
      if (!m) return listItem(alias, catalog ? "The project no longer allows it, so it cannot use it." : "", remove);
      return listItem(modelName(m), m.description || m.does, pill(m.label), remove);
    }),
    ["No other models", "Models it may ask questions, and models that turn recordings into text."],
  );
}
