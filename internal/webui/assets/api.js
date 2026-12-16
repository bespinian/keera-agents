// The panel API client.
//
// Every mutating call carries the session's CSRF token. It comes from
// /api/v1/me, not a cookie, so a page that has not loaded its identity cannot
// change anything.
//
// An operator's calls name the organisation in view with ?org_id, as in
// Keera Gateway.

export class ApiError extends Error {
  constructor(status, message, code) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

let csrf = "";

export function setCsrf(token) {
  csrf = token || "";
}

let orgID = "";

let onSignedOut = null;

/** whenSignedOut calls fn when a call finds that the sign-in has ended, as
 *  overnight in a tab left open. null stops it. */
export function whenSignedOut(fn) {
  onSignedOut = fn;
}

/** setOrg names the organisation an operator's calls are for. Empty is
 *  their own. */
export function setOrg(id) {
  orgID = id || "";
}

// withOrg adds the organisation in view to an API path.
function withOrg(path) {
  if (!orgID || !path.startsWith(V1 + "/")) return path;
  return path + (path.includes("?") ? "&" : "?") + "org_id=" + encodeURIComponent(orgID);
}

// request sends one call and decodes the answer. raw returns the response,
// for a body that streams. A refusal is an ApiError either way.
async function request(method, path, body, { raw, signal } = {}) {
  const headers = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (csrf && method !== "GET") headers["X-CSRF-Token"] = csrf;

  let res;
  try {
    res = await fetch(withOrg(path), {
      method,
      headers,
      credentials: "same-origin",
      body: body === undefined ? undefined : JSON.stringify(body),
      signal,
    });
  } catch (e) {
    if (e && e.name === "AbortError") throw e;
    throw new ApiError(0, "Keera Agents is unreachable. Check your connection and try again.");
  }

  if (raw && res.ok) return res;
  if (res.status === 204) return null;

  const text = await res.text();
  let payload = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }
  if (!res.ok) {
    if (res.status === 401 && onSignedOut) onSignedOut();
    const err = payload && payload.error ? payload.error : {};
    throw new ApiError(res.status, sentence(err.message) || fallback(res.status), err.code);
  }
  return payload;
}

/** sentence makes the server's message, written to go into others such as
 *  the CLI's, read as one on its own: capital first, full stop last. */
export function sentence(message) {
  if (!message) return "";
  const s = message[0].toUpperCase() + message.slice(1);
  return /[.!?]$/.test(s) ? s : s + ".";
}

/** fallback says what went wrong when the answer has no message, as from a
 *  proxy in front of Keera Agents. */
function fallback(status) {
  if (status >= 500) return "Keera Agents did not answer. Try again in a moment.";
  return `That did not work (error ${status}).`;
}

const get = (path, opts) => request("GET", path, undefined, opts);
const post = (path, body = {}) => request("POST", path, body);
const patch = (path, body) => request("PATCH", path, body);
const put = (path, body) => request("PUT", path, body);
const del = (path) => request("DELETE", path);

function query(params) {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params || {})) {
    if (v !== undefined && v !== null && v !== "") q.set(k, v);
  }
  const s = q.toString();
  return s ? "?" + s : "";
}

// path encodes each value put into it, so an id is one segment.
const path = (strings, ...values) => strings.reduce((s, part, i) => s + encodeURIComponent(values[i - 1]) + part);

const V1 = "/api/v1";

// machine is the path of an agent or a workspace, by its kind.
const machine = (m) => V1 + (m.kind === "workspace" ? path`/workspaces/${m.id}` : path`/agents/${m.id}`);

/** found is what p gives, or null when the API answers 404. */
export function found(p) {
  return p.catch((err) => {
    if (err.status === 404) return null;
    throw err;
  });
}

export const api = {
  authConfig: () => get("/auth/config"),
  // Signing in is a page the browser goes to, not a call.
  loginURL: (provider) => "/auth/login" + query({ provider }),
  silentLoginURL: () => "/auth/login?silent=1",
  signOut: () => post("/auth/logout"),
  // The gateway's operator key, which it checks. It is not kept.
  operatorSignIn: (key) => post("/auth/local", { key }),

  me: () => get(V1 + "/me"),
  // Operators only: every organisation, with its agents and tasks.
  orgs: () => get(V1 + "/orgs"),
  switchOrg: (orgID) => post(V1 + "/me/org", { org_id: orgID }),
  catalog: (projectID) => get(V1 + "/catalog" + query({ project_id: projectID })),
  // Administrators only: whom they can create an agent for.
  members: () => get(V1 + "/members"),
  overview: (since) => get(V1 + "/overview" + query({ since })),
  setup: () => get(V1 + "/setup"),

  agents: () => get(V1 + "/agents"),
  agent: (id) => get(V1 + path`/agents/${id}`),
  agentActivity: (id, since) => get(V1 + path`/agents/${id}/activity` + query({ since })),
  workspaceActivity: (id, since) => get(V1 + path`/workspaces/${id}/activity` + query({ since })),
  createAgent: (body) => post(V1 + "/agents", body),
  updateAgent: (id, body) => patch(V1 + path`/agents/${id}`, body),
  // updateMachine saves changes to an agent or a workspace.
  updateMachine: (m, body) => patch(machine(m), body),
  // An administrator becomes the owner, as when the owner left.
  takeOverAgent: (id) => post(V1 + path`/agents/${id}/take-over`),
  giveTask: (id, prompt) => post(V1 + path`/agents/${id}/tasks`, { prompt }),

  // These take an agent or a workspace, m, with its id and kind.
  deleteMachine: (m) => del(machine(m)),
  // action is start, stop or restart.
  machineAction: (m, action) => post(machine(m) + path`/${action}`),
  machineCost: (m) => get(machine(m) + "/cost"),
  machineLogs: (m, signal) => get(machine(m) + "/logs?follow=1", { raw: true, signal }),
  addBinding: (m, body) => post(machine(m) + "/bindings", body),
  // Gives exactly these skills, by id.
  setSkills: (m, skills) => put(machine(m) + "/skills", { skills }),
  // modes, if given, keeps the bindings of those modes.
  bindings: (modes) => get(V1 + "/bindings" + query({ mode: (modes || []).join(",") })),
  updateBinding: (id, body) => patch(V1 + path`/bindings/${id}`, body),
  deleteBinding: (id) => del(V1 + path`/bindings/${id}`),

  schedules: (agentID) => get(V1 + "/schedules" + query({ agent_id: agentID })),
  createSchedule: (body) => post(V1 + "/schedules", body),
  updateSchedule: (id, body) => patch(V1 + path`/schedules/${id}`, body),
  deleteSchedule: (id) => del(V1 + path`/schedules/${id}`),
  runSchedule: (id) => post(V1 + path`/schedules/${id}/run`),
  previewSchedule: (cron, timezone, signal) =>
    request("POST", V1 + "/schedules/preview", { cron, timezone }, { signal }),

  squads: () => get(V1 + "/squads"),
  squad: (id) => get(V1 + path`/squads/${id}`),
  createSquad: (body) => post(V1 + "/squads", body),
  updateSquad: (id, body) => patch(V1 + path`/squads/${id}`, body),
  deleteSquad: (id) => del(V1 + path`/squads/${id}`),
  createCard: (squadID, body) => post(V1 + path`/squads/${squadID}/cards`, body),
  card: (id) => get(V1 + path`/cards/${id}`),
  updateCard: (id, body) => patch(V1 + path`/cards/${id}`, body),
  deleteCard: (id) => del(V1 + path`/cards/${id}`),
  comment: (id, body) => post(V1 + path`/cards/${id}/comments`, { body }),

  skills: () => get(V1 + "/skills"),
  skill: (id) => get(V1 + path`/skills/${id}`),
  createSkill: (body) => post(V1 + "/skills", body),
  updateSkill: (id, body) => patch(V1 + path`/skills/${id}`, body),
  deleteSkill: (id) => del(V1 + path`/skills/${id}`),
  // file is a SKILL.md or a zip, as base64. It answers what the file holds,
  // to save with createSkill or updateSkill.
  parseSkill: (file) => post(V1 + "/skills/parse", { file }),
  // A link, not a call: the browser downloads the zip.
  skillDownloadURL: (id) => withOrg(V1 + path`/skills/${id}/download`),

  // params: agent_id, state, source, limit, before.
  tasks: (params) => get(V1 + "/tasks" + query(params)),
  taskFacets: (params) => get(V1 + "/tasks/facets" + query(params)),
  task: (id) => get(V1 + path`/tasks/${id}`),
  taskEvents: (id, after) => get(V1 + path`/tasks/${id}/events` + query({ after })),
  cancelTask: (id) => post(V1 + path`/tasks/${id}/cancel`),

  connectionKinds: () => get(V1 + "/connection-kinds"),
  connections: () => get(V1 + "/connections"),
  connection: (id) => get(V1 + path`/connections/${id}`),
  createConnection: (body) => post(V1 + "/connections", body),
  updateConnection: (id, body) => patch(V1 + path`/connections/${id}`, body),
  deleteConnection: (id) => del(V1 + path`/connections/${id}`),
  checkConnection: (id) => post(V1 + path`/connections/${id}/check`),
  folders: (id, parent) => get(V1 + path`/connections/${id}/folders` + query({ parent })),
  channels: (id) => get(V1 + path`/connections/${id}/channels`),
  // Answers { url }, where the browser goes to sign in to the service.
  connectAccount: (id) => post(V1 + path`/connections/${id}/account`),
  disconnectAccount: (id) => del(V1 + path`/connections/${id}/account`),

  audit: (limit, before) => get(V1 + "/audit" + query({ limit, before })),
  // month is YYYY-MM; empty is this one.
  billing: (month) => get(V1 + "/billing" + query({ month })),
  usage: (groupBy, since) => get(V1 + "/usage" + query({ group_by: groupBy, since })),

  // all lists every workspace in the organisation, for an administrator.
  workspaces: (all) => get(V1 + "/workspaces" + query({ all: all ? "true" : "" })),
  workspace: (id) => get(V1 + path`/workspaces/${id}`),
  createWorkspace: (body) => post(V1 + "/workspaces", body),
  updateWorkspace: (id, body) => patch(V1 + path`/workspaces/${id}`, body),

  sshKeys: () => get(V1 + "/me/ssh-keys"),
  addSSHKey: (body) => post(V1 + "/me/ssh-keys", body),
  deleteSSHKey: (id) => del(V1 + path`/me/ssh-keys/${id}`),
};
