// Triggers: what starts the organisation's agents' tasks. Their schedules,
// the chats they answer in, and the folders and mailboxes they watch, as
// on each agent's Triggers tab. Squads have their own page.

import { api } from "../api.js";
import { h, table, kindMark, rowLink, stamp, plural } from "../ui.js";
import { agentPath, kindLabel, section, sections, addButton } from "../common.js";
import { WORK_MODES, bindingWhat, modePill, targetText } from "./bindings.js";
import { scheduleTable, openScheduleEditor } from "./schedules.js";

export async function triggersView(ctx) {
  const [b, s, a, k] = await Promise.all([
    api.bindings(WORK_MODES),
    api.schedules(),
    api.agents(),
    api.connectionKinds().catch(() => ({ data: [] })),
  ]);
  const bindings = b.data || [];
  const schedules = s.data || [];
  const agents = a.data || [];
  const kinds = k.data || [];
  const count = bindings.length + schedules.length;
  ctx.setSubtitle(`${count} ${plural(count, "trigger")}`);
  const editable = agents.filter((x) => x.can_edit);
  return sections(
    section(
      "Schedules",
      editable.length
        ? addButton("Create schedule", () => openScheduleEditor(ctx, { agents: editable, onSaved: ctx.reload }))
        : null,
      scheduleTable(ctx, schedules, { agents, showAgent: true, onChange: ctx.reload }),
    ),
    section("Channels", null, channelsTable(ctx, bindings, kinds)),
  );
}

/** channelsTable lists every agent's channels: the chats it answers in and
 *  the folders and mailboxes it watches. Each is changed on its agent's
 *  Triggers tab, where its row leads. */
function channelsTable(ctx, bindings, kinds) {
  const open = (b) => agentPath(b.agent_id, "triggers");
  const where = (b) => b.label || targetText(b, kinds);
  return table(
    [
      {
        label: "Agent",
        sortKey: (b) => b.agent_name.toLowerCase(),
        cell: (b) => rowLink(ctx, open(b), b.agent_name),
      },
      {
        label: "Where",
        sortKey: (b) => where(b).toLowerCase(),
        cell: (b) =>
          h(
            "div",
            { class: "row" },
            h("span", { class: "tile-mark tile-mark-sm" }, kindMark(b.kind, kinds)),
            h(
              "div",
              { class: "stack" },
              h("strong", {}, where(b)),
              h("span", { class: "faint small" }, b.connection_name, " · ", kindLabel(b.kind, kinds)),
            ),
          ),
      },
      { label: "Mode", shrink: true, sortKey: (b) => b.mode, cell: modePill },
      { label: "What it does", cell: (b) => bindingWhat(b, kinds) },
      {
        label: "Added",
        shrink: true,
        num: true,
        sortKey: (b) => b.created_at,
        sortDir: "desc",
        cell: (b) => stamp(b.created_at),
      },
    ],
    bindings,
    {
      ctx,
      open,
      sortBy: "Agent",
      emptyTitle: "No channels yet",
      emptyBody: "Connect an agent to a chat it answers in, or a folder or mailbox it watches, on its Triggers tab.",
    },
  );
}
