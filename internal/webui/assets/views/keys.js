// A link from Keera Gateway to the agent or workspace that holds one of its
// keys: /keys/<gateway key id>. The gateway knows the key, not the agent.

import { api } from "../api.js";
import { h, gone, isAdmin } from "../ui.js";
import { agentPath, workspacePath } from "../common.js";

export async function keyView(ctx) {
  const [agents, workspaces] = await Promise.all([api.agents(), api.workspaces(isAdmin(ctx))]);
  const holds = (a) => a.gateway_key_id === ctx.param;
  const agent = (agents.data || []).find(holds);
  const workspace = agent ? null : (workspaces.data || []).find(holds);
  const path = agent ? agentPath(agent.id) : workspace ? workspacePath(workspace.id) : "";
  if (path) {
    history.replaceState({}, "", path);
    ctx.reload();
    return h("div");
  }
  return gone(
    ctx,
    "/agents",
    "Agents",
    "No agent holds this key",
    "The agent has a new key since, it was deleted, or you may not change it.",
  );
}
