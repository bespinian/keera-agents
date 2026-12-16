package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/dispatch"
	"github.com/bespinian/keera-agents/internal/fleet"
	"github.com/bespinian/keera-agents/internal/gateway"
	"github.com/bespinian/keera-agents/internal/id"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/runtime"
	"github.com/bespinian/keera-agents/internal/store"
)

// agentView is an agent as the panel shows it.
type agentView struct {
	store.Agent
	Queued        int    `json:"queued"`
	RunningTaskID string `json:"running_task_id"`
	CanEdit       bool   `json:"can_edit"`
	// CanGive is whether the caller may give it work.
	CanGive bool `json:"can_give"`
	// Models are its other models, of any kind.
	Models []string `json:"models"`
	// BindingCount counts what the agent is bound to: chats, folders,
	// repositories and services.
	BindingCount int `json:"binding_count"`
	// GatewayKeyID links the agent to its key in Keera Gateway.
	GatewayKeyID string `json:"gateway_key_id,omitempty"`
}

// canEdit: the owner and the organisation's administrators change an agent.
func canEdit(p Principal, a store.Agent) bool { return a.OwnerID == p.UserID || p.CanAdmin() }

// seesMachine says whether p may see an agent or workspace listed with
// something else. Another member's workspace is private, as on its own
// routes.
func seesMachine(p Principal, kind, ownerID string) bool {
	return kind == store.KindAgent || ownerID == p.UserID || p.CanAdmin()
}

func canGive(p Principal, a store.Agent) bool {
	ok, _ := dispatch.May(a, p.User())
	return ok
}

func viewAgent(p Principal, a store.Agent, l store.AgentLoad, bindings int) agentView {
	return agentView{
		Agent: a, Queued: l.Queued, RunningTaskID: l.RunningTaskID,
		CanEdit: canEdit(p, a), CanGive: canGive(p, a), BindingCount: bindings, Models: a.Models(),
		GatewayKeyID: gatewayKeyID(p, a),
	}
}

// gatewayKeyID is the agent's key in Keera Gateway, for those who may
// change the agent only, as they are who see the key there.
func gatewayKeyID(p Principal, a store.Agent) string {
	if !canEdit(p, a) {
		return ""
	}
	return a.GatewayKeyID
}

// writeAgent answers a changed agent as the list shows it.
func (s *Server) writeAgent(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error {
	l, err := s.st.AgentLoad(r.Context(), a.ID)
	if err != nil {
		return err
	}
	bindings, err := s.st.AgentBindingCount(r.Context(), a.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, viewAgent(p, a, l, bindings))
}

// loadAgent finds an agent in the caller's organisation. Another
// organisation's agent is not found, not forbidden, so ids say nothing. Nor
// is a workspace: the agents' routes do not serve them.
func (s *Server) loadAgent(r *http.Request, p Principal, id string) (store.Agent, error) {
	a, err := s.st.Agent(r.Context(), id)
	return a, found(err, a.OrgID == p.OrgID && a.Kind == store.KindAgent, "agent")
}

func (s *Server) editableAgent(r *http.Request, p Principal, id string) (store.Agent, error) {
	a, err := s.loadAgent(r, p, id)
	if err == nil && !canEdit(p, a) {
		return a, forbid("only " + a.OwnerEmail + " and administrators can change " + a.Name)
	}
	return a, err
}

// machineHandler serves a request about an agent or a workspace that onAgent
// or onWorkspace found, and checked the caller may change.
type machineHandler func(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error

// onAgent serves f for the agent in the path, if the caller may change it.
func (s *Server) onAgent(f machineHandler) handler {
	return func(w http.ResponseWriter, r *http.Request, p Principal) error {
		a, err := s.editableAgent(r, p, r.PathValue("id"))
		if err != nil {
			return err
		}
		return f(w, r, p, a)
	}
}

// givableAgent finds an agent the caller may give work to now.
func (s *Server) givableAgent(r *http.Request, p Principal, id string) (store.Agent, error) {
	a, err := s.loadAgent(r, p, id)
	if err != nil {
		return a, err
	}
	if allowed, why := dispatch.May(a, p.User()); !allowed {
		return a, forbid(why)
	}
	if !a.Enabled {
		return a, agentStopped(p, a)
	}
	return a, nil
}

// agentStopped refuses work for a stopped agent, which would otherwise wait
// until someone starts it.
func agentStopped(p Principal, a store.Agent) error {
	then := "start it first"
	if !canEdit(p, a) {
		then = "ask " + a.OwnerEmail + " to start it"
	}
	return refuse(http.StatusConflict, "agent_stopped", a.Name+" is stopped; "+then)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request, p Principal) error {
	agents, err := s.st.Agents(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	loads, err := s.st.AgentLoads(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	counts, err := s.st.AgentBindingCounts(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	out := make([]agentView, 0, len(agents))
	for _, a := range agents {
		out = append(out, viewAgent(p, a, loads[a.ID], counts[a.ID]))
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request, p Principal) error {
	a, err := s.loadAgent(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	ctx := r.Context()
	bindings, err := s.st.AgentBindings(ctx, a.ID)
	if err != nil {
		return err
	}
	schedules, err := s.st.Schedules(ctx, p.OrgID, a.ID)
	if err != nil {
		return err
	}
	l, err := s.st.AgentLoad(ctx, a.ID)
	if err != nil {
		return err
	}
	skills, err := s.st.AgentSkills(ctx, a.ID)
	if err != nil {
		return err
	}
	type stats struct {
		LastTaskAt *time.Time `json:"last_task_at"`
	}
	return writeJSON(w, http.StatusOK, struct {
		agentView
		Bindings  []store.Binding `json:"bindings"`
		Schedules []scheduleView  `json:"schedules"`
		Skills    []store.Skill   `json:"skills"`
		Stats     stats           `json:"stats"`
	}{
		agentView: viewAgent(p, a, l, len(bindings)),
		Bindings:  bindings, Schedules: viewSchedules(schedules), Skills: skills, Stats: stats{l.LastTaskAt},
	})
}

// agentActivity is the dashboard's chart for one agent. Everyone in the
// organisation sees the agent, so everyone sees its counts.
func (s *Server) agentActivity(w http.ResponseWriter, r *http.Request, p Principal) error {
	a, err := s.loadAgent(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	act, err := s.taskActivity(r, p.OrgID, a.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, act)
}

// agentInput is what people set. Pointers tell a PATCH which fields it
// changes.
type agentInput struct {
	Name         *string `json:"name"`
	Icon         *string `json:"icon"`
	Description  *string `json:"description"`
	Instructions *string `json:"instructions"`
	Model        *string `json:"model"`
	// Models are other models it may use as tools, of any kind: chat models
	// to ask and transcription models. Empty offers none.
	Models *[]string `json:"models"`
	// MCPServers stays raw, so a PATCH tells null, every server the project
	// allows, from leaving the field out.
	MCPServers    json.RawMessage `json:"mcp_servers"`
	Builtins      *[]string       `json:"builtins"`
	MaxSteps      *int            `json:"max_steps"`
	Access        *string         `json:"access"`
	AllowedEmails *[]string       `json:"allowed_emails"`
	BudgetMicros  *int64          `json:"budget_micros"`
	Class         *runtime.Class  `json:"class"`
	Image         *string         `json:"image"`
	ProjectID     *string         `json:"project_id"`
	// OwnerID is only read on create. Taking over is how an owner changes
	// later, as it needs a new key.
	OwnerID *string `json:"owner_id"`
}

var (
	agentName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,59}$`)
	// The panel holds the icons; a name it does not know shows the default.
	agentIcon = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
)

// checkCatalog asks the gateway whether the project allows the models and
// MCP servers that in sets. A new project checks them all. It sorts the
// agent's other models by kind into a.
func (s *Server) checkCatalog(ctx context.Context, a *store.Agent, in agentInput) error {
	all := in.ProjectID != nil
	if !all && in.Model == nil && in.Models == nil && in.MCPServers == nil {
		return nil
	}
	cat, err := s.gw.Catalog(ctx, a.OrgID, a.ProjectID)
	if err != nil {
		return fmt.Errorf("could not check the models with Keera Gateway: %w", err)
	}
	a.ProjectID = cat.ProjectID
	allowed := func(refs []gateway.CatalogRef, alias string) bool {
		_, ok := gateway.Find(refs, alias)
		return ok
	}
	mcpAllowed := func(alias string) bool {
		return slices.ContainsFunc(cat.MCPServers, func(r gateway.MCPRef) bool { return r.Alias == alias })
	}
	if (all || in.Model != nil) && !allowed(cat.Models, a.Model) {
		return fmt.Errorf("the project does not allow the model %q; choose one from the list", a.Model)
	}
	// Its other models are sorted by kind here, as each kind is a tool of
	// its own: chat models it asks, transcription models that hear audio.
	if all || in.Models != nil {
		models := a.Models()
		if in.Models != nil {
			models = cleanList(*in.Models)
		}
		var ask, speech []string
		for _, m := range models {
			switch {
			case allowed(cat.Models, m):
				ask = append(ask, m)
			case allowed(cat.TranscriptionModels, m):
				speech = append(speech, m)
			default:
				return fmt.Errorf("the project does not allow the model %q; choose one from the list", m)
			}
		}
		a.AskModels, a.TranscriptionModels = ask, speech
	}
	if all || in.MCPServers != nil {
		for _, m := range a.MCPServers {
			if !mcpAllowed(m) {
				return fmt.Errorf("the project does not allow the MCP server %q; choose one from the list", m)
			}
		}
	}
	return nil
}

// mcpServersOf reads mcp_servers: null is every server the project allows,
// a list only those.
func mcpServersOf(raw json.RawMessage) ([]string, error) {
	var in []string
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, errors.New("mcp_servers is a list of MCP servers' aliases, or null for all")
	}
	if in == nil {
		return nil, nil
	}
	return cleanList(in), nil
}

// cleanList trims, sorts and dedupes xs, dropping empty ones. It never
// returns nil: for mcp_servers, nil means all.
func cleanList(xs []string) []string {
	out := []string{}
	for _, x := range xs {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// maxSteps is the highest step limit one can set, so a typo cannot overflow
// the column.
const maxSteps = 10000

// apply checks in and writes it onto a. Only administrators choose a
// project or an image: both decide what the agent may reach.
func (s *Server) apply(ctx context.Context, p Principal, a *store.Agent, in agentInput) error {
	if in.Name != nil {
		a.Name = strings.TrimSpace(*in.Name)
	}
	if !agentName.MatchString(a.Name) {
		return errors.New("a name is 1 to 60 letters, digits, spaces, dots, hyphens or underscores, " +
			"starting with a letter or digit")
	}
	if in.Icon != nil {
		if !agentIcon.MatchString(*in.Icon) {
			return errors.New("an icon is named with up to 32 lowercase letters, digits or hyphens")
		}
		a.Icon = *in.Icon
	}
	if in.Description != nil {
		a.Description = trim(*in.Description, 500)
	}
	if in.Instructions != nil {
		if len(*in.Instructions) > 32<<10 {
			return errors.New("the instructions are longer than 32 KiB")
		}
		a.Instructions = strings.TrimSpace(*in.Instructions)
	}
	if in.ProjectID != nil && *in.ProjectID != a.ProjectID {
		if !p.CanAdmin() {
			return errors.New("only an administrator can choose an agent's project")
		}
		a.ProjectID = *in.ProjectID
	}
	if in.Model != nil {
		a.Model = strings.TrimSpace(*in.Model)
	}
	if in.MCPServers != nil {
		servers, err := mcpServersOf(in.MCPServers)
		if err != nil {
			return err
		}
		a.MCPServers = servers
	}
	if err := s.checkCatalog(ctx, a, in); err != nil {
		return err
	}
	if in.Builtins != nil {
		for _, b := range *in.Builtins {
			if !slices.Contains(protocol.Builtins, b) {
				return fmt.Errorf("there is no tool called %q", b)
			}
		}
		a.Builtins = slices.Compact(slices.Sorted(slices.Values(*in.Builtins)))
	}
	if in.MaxSteps != nil {
		a.MaxSteps = *in.MaxSteps
	}
	if a.MaxSteps < 0 || a.MaxSteps > maxSteps {
		return fmt.Errorf("max steps must be from 0, for no limit, to %d", maxSteps)
	}
	if in.Access != nil {
		a.Access = *in.Access
	}
	if !slices.Contains([]string{store.AccessOwner, store.AccessOrg, store.AccessPeople}, a.Access) {
		return errors.New("access must be owner, org or people")
	}
	if in.AllowedEmails != nil {
		var emails []string
		for _, e := range *in.AllowedEmails {
			e = strings.ToLower(strings.TrimSpace(e))
			if e == "" {
				continue
			}
			if _, err := mail.ParseAddress(e); err != nil {
				return fmt.Errorf("%q is not an email address", e)
			}
			emails = append(emails, e)
		}
		a.AllowedEmails = slices.Compact(slices.Sorted(slices.Values(emails)))
	}
	if in.BudgetMicros != nil {
		if *in.BudgetMicros < 0 {
			return errors.New("the budget cannot be negative")
		}
		a.BudgetMicros = *in.BudgetMicros
	}
	if in.Class != nil {
		c := in.Class.WithDefaults()
		if err := s.fleet.CheckClass(c); err != nil {
			return err
		}
		// A machine's volume keeps the size it was made with: Kubernetes
		// cannot change a StatefulSet's claims. Billing goes by the class, so
		// it must keep saying that size. A new agent has no class yet.
		if _, _, was := a.Class.Size(); a.Class.Disk != "" {
			if _, _, now := c.Size(); now != was {
				return errors.New("the disk is fixed once the machine exists")
			}
			c.Disk = a.Class.Disk
		}
		if tiers := s.fleet.Tiers(); len(tiers) > 0 && !slices.Contains(tiers, c.Isolation) {
			return fmt.Errorf("this deployment has no %q isolation", c.Isolation)
		}
		a.Class = c
	}
	if in.Image != nil && *in.Image != a.Image {
		if !p.CanAdmin() {
			return errors.New("only an administrator can choose an agent's image")
		}
		a.Image = strings.TrimSpace(*in.Image)
	}
	return nil
}

// newClass is a new agent's or workspace's machine. With no tier named, it
// is the strongest this deployment has, since an agent runs code a model
// wrote.
func (s *Server) newClass(in *runtime.Class) *runtime.Class {
	return classFor(in, s.fleet.Tiers())
}

func classFor(in *runtime.Class, tiers []runtime.Isolation) *runtime.Class {
	c := runtime.DefaultClass
	// DefaultClass names a tier this deployment may not have.
	c.Isolation = ""
	if in != nil {
		c = *in
	}
	if c.Isolation == "" {
		c.Isolation = strongestTier(tiers)
	}
	return &c
}

func strongestTier(tiers []runtime.Isolation) runtime.Isolation {
	for _, t := range []runtime.Isolation{runtime.VM, runtime.Isolated} {
		if slices.Contains(tiers, t) {
			return t
		}
	}
	if len(tiers) == 0 {
		// No runtime yet: the default, checked again when one is set up.
		return runtime.DefaultClass.Isolation
	}
	return runtime.Standard
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request, p Principal) error {
	var in agentInput
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if in.Model == nil {
		return badRequest("choose a model")
	}
	a := store.Agent{
		ID: id.New("agt"), OrgID: p.OrgID, OwnerID: p.UserID, OwnerEmail: p.Email, OwnerName: p.Name,
		Access: store.AccessOwner, Enabled: true,
		Builtins: []string{protocol.BuiltinMemory, protocol.BuiltinFiles},
		// No MCP servers until someone adds them, or chooses all.
		MCPServers: []string{},
	}
	if err := s.setOwner(r, p, &a, in.OwnerID); err != nil {
		return err
	}
	in.Class = s.newClass(in.Class)
	if err := s.apply(r.Context(), p, &a, in); err != nil {
		return badRequest(err.Error())
	}
	out, err := s.st.CreateAgent(r.Context(), a)
	if err = saved(err, "name_taken", "another agent in this organisation is called "+a.Name); err != nil {
		return err
	}
	s.record(r.Context(), p, "agent.create", out.ID, map[string]any{
		"name": out.Name, "model": out.Model, "owner": out.OwnerEmail,
	})
	out = s.startLater(r.Context(), out)
	// A new agent has no tasks and no bindings yet.
	return writeJSON(w, http.StatusCreated, viewAgent(p, out, store.AgentLoad{}, 0))
}

// setOwner makes a new agent or workspace someone else's, when an
// administrator names another active member of the organisation. It spends
// in their name.
func (s *Server) setOwner(r *http.Request, p Principal, a *store.Agent, userID *string) error {
	if userID == nil || *userID == "" || *userID == p.UserID {
		return nil
	}
	if !p.CanAdmin() {
		return forbid("only an administrator can create one for someone else")
	}
	u, err := s.gw.UserByID(r.Context(), p.OrgID, *userID)
	if gateway.Gone(u, err) {
		return badRequest("the owner must be an active member of this organisation")
	}
	if err != nil {
		return gatewayErr(err)
	}
	a.OwnerID, a.OwnerEmail, a.OwnerName = u.ID, u.Email, u.Name
	return nil
}

// rekeyIfChanged gives a changed agent or workspace a new key when its
// project, budget or MCP servers changed, as the key carries them. If that
// fails, the background rounds try again.
func (s *Server) rekeyIfChanged(ctx context.Context, a store.Agent) {
	if !a.KeyStale() {
		return
	}
	if err := s.fleet.Rekey(ctx, a.ID); err != nil {
		s.log.Warn("could not replace a key; trying again later", a.Kind, a.ID, "error", err)
	}
}

// startLater starts a new or changed agent's machine in the background:
// pulling an image can take minutes. It is marked starting at once, so the
// panel shows that and watches it come up. It returns a as it now is.
func (s *Server) startLater(ctx context.Context, a store.Agent) store.Agent {
	if !s.fleet.Runs() || !a.Enabled {
		return a
	}
	prev, prevDetail := a.State, a.StateDetail
	if err := s.st.SetAgentState(ctx, a.ID, store.AgentStarting, ""); err == nil {
		a.State, a.StateDetail = store.AgentStarting, ""
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := s.fleet.Start(ctx, a); err != nil {
			s.log.Warn("could not start a machine", a.Kind, a.ID, "error", err)
			// Refused before its machine was touched, as for credit: it
			// is as it was.
			if now, err := s.st.Agent(ctx, a.ID); err == nil && now.State == store.AgentStarting {
				_ = s.st.SetAgentState(ctx, a.ID, prev, prevDetail)
			}
		}
	}()
	return a
}

func (s *Server) updateAgent(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error {
	var in agentInput
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if in.OwnerID != nil && *in.OwnerID != a.OwnerID {
		return badRequest("an agent's owner changes only when an administrator takes it over")
	}
	before := a
	if err := s.apply(r.Context(), p, &a, in); err != nil {
		return badRequest(err.Error())
	}
	out, err := s.saveMachine(r, p, before, a, "another agent in this organisation is called "+a.Name)
	if err != nil {
		return err
	}
	return s.writeAgent(w, r, p, out)
}

// saveMachine saves a changed agent or workspace. taken is the answer when
// its name is taken.
func (s *Server) saveMachine(r *http.Request, p Principal, before, a store.Agent, taken string) (store.Agent, error) {
	out, err := s.st.UpdateAgent(r.Context(), a)
	if err = saved(err, "name_taken", taken); err != nil {
		return out, err
	}
	s.record(r.Context(), p, a.Kind+".update", out.ID, map[string]any{"name": out.Name})
	// Instructions and the model reach the runtime at its next task.
	s.rekeyIfChanged(r.Context(), out)
	// A new image or machine needs a new container. So does a workspace's
	// experience, which its runtime starts once. The volume stays.
	if out.Enabled && (before.Image != out.Image || before.Class != out.Class || before.Experience != out.Experience) {
		out = s.startLater(r.Context(), out)
	}
	return out, nil
}

// deleteMachine deletes an agent or a workspace, with its machine.
func (s *Server) deleteMachine(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error {
	if err := s.fleet.Delete(r.Context(), a); err != nil {
		return runtimeErr(err)
	}
	s.record(r.Context(), p, a.Kind+".delete", a.ID, map[string]any{"name": a.Name})
	return noContent(w)
}

// setEnabled starts, stops or restarts an agent or a workspace. A restart
// replaces its machine and keeps its files.
func (s *Server) setEnabled(enabled, restart bool) machineHandler {
	return func(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error {
		if !s.fleet.Runs() && enabled {
			return refuse(http.StatusConflict, "no_runtime", fleet.ErrNoRuntime.Error())
		}
		out, err := s.st.SetEnabled(r.Context(), a.ID, enabled)
		if err != nil {
			return err
		}
		action := ".stop"
		switch {
		case restart:
			action = ".restart"
		case enabled:
			action = ".start"
		}
		s.record(r.Context(), p, a.Kind+action, a.ID, map[string]any{"name": a.Name})
		if enabled {
			err = s.fleet.Start(r.Context(), out)
		} else {
			err = s.fleet.Stop(r.Context(), out, "the "+a.Kind+" was stopped")
		}
		if err != nil {
			return runtimeErr(err)
		}
		// The fleet may have changed the row; without it, the one set above
		// still holds what was asked.
		if fresh, err := s.st.Agent(r.Context(), a.ID); err == nil {
			out = fresh
		}
		if out.Kind == store.KindWorkspace {
			return writeJSON(w, http.StatusOK, viewWorkspace(p, out))
		}
		return s.writeAgent(w, r, p, out)
	}
}

// takeOverAgent makes the caller the owner, as when the owner left. Only an
// administrator may: the agent's spend and actions become the new owner's.
func (s *Server) takeOverAgent(w http.ResponseWriter, r *http.Request, p Principal) error {
	a, err := s.loadAgent(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	if !p.CanAdmin() {
		return forbid("only an administrator can take over an agent")
	}
	if err := s.st.SetOwner(r.Context(), a.ID, p.UserID, p.Email, p.Name); err != nil {
		return err
	}
	// The agent is taken over once the owner is saved. A key the gateway
	// could not replace now stays stale, and RekeyStale replaces it soon.
	if err := s.fleet.Rekey(r.Context(), a.ID); err != nil {
		s.log.Warn("could not replace a key; trying again later", "agent", a.ID, "error", err)
	}
	_ = s.st.SetAgentState(r.Context(), a.ID, a.State, "")
	s.record(r.Context(), p, "agent.take_over", a.ID, map[string]string{"previous_owner": a.OwnerEmail})
	out, err := s.st.Agent(r.Context(), a.ID)
	if err != nil {
		return err
	}
	return s.writeAgent(w, r, p, out)
}

// streamLogs answers with a machine's output, and with ?follow=1 what it
// prints next. Once the output has started, it returns nil: the status is
// already sent.
func (s *Server) streamLogs(w http.ResponseWriter, r *http.Request, _ Principal, a store.Agent) error {
	follow, _ := strconv.ParseBool(r.URL.Query().Get("follow"))
	rc, err := s.fleet.Logs(r.Context(), a.ID, follow)
	if errors.Is(err, runtime.ErrNotFound) {
		return refuse(http.StatusNotFound, "no_machine", "this "+a.Kind+" has no running machine to read")
	}
	if err != nil {
		return runtimeErr(err)
	}
	defer func() { _ = rc.Close() }()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Streaming outlives the server's write timeout.
	rw := http.NewResponseController(w)
	_ = rw.SetWriteDeadline(time.Time{})
	buf := make([]byte, 32<<10)
	for {
		n, err := rc.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return nil
			}
			_ = rw.Flush()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && r.Context().Err() == nil {
				s.log.Debug("log stream ended", "agent", a.ID, "error", err)
			}
			return nil
		}
	}
}

// giveTask queues a task typed in the panel. The agent's access rule
// applies, as for a chat message.
func (s *Server) giveTask(w http.ResponseWriter, r *http.Request, p Principal) error {
	a, err := s.givableAgent(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in struct {
		Prompt string `json:"prompt"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	t, err := s.disp.Submit(r.Context(), store.Task{
		OrgID: p.OrgID, AgentID: a.ID, Source: protocol.SourceManual,
		Origin:        store.Origin{Label: "Panel"},
		Prompt:        in.Prompt,
		Context:       "A task from " + p.Email + ", typed in the Keera Agents panel. Your answer is shown there.",
		RequestedBy:   p.Email,
		RequestedByID: p.UserID,
	})
	if err != nil {
		return submitErr(err)
	}
	return writeJSON(w, http.StatusCreated, t)
}

// submitErr is why a task could not be queued.
func submitErr(err error) error {
	if errors.Is(err, dispatch.ErrNoPrompt) {
		return badRequest(err.Error())
	}
	return err
}

// ------------------------------------------------------------ bindings

// bindingInput is where and how an agent or a workspace uses a connection.
type bindingInput struct {
	Target string `json:"target"`
	Label  string `json:"label"`
	Mode   string `json:"mode"`
	Prompt string `json:"prompt"`
	// Tools are the API connector's tools it may use. Left out, it may
	// use all of them, including tools added later.
	Tools []string `json:"tools"`
}

// bind connects an agent or a workspace to a connection.
func (s *Server) bind(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error {
	var in struct {
		ConnectionID string `json:"connection_id"`
		bindingInput
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	c, err := s.loadConnection(r, p, in.ConnectionID)
	if err != nil {
		return err
	}
	if err := s.checkBinding(a, c, &in.bindingInput); err != nil {
		return err
	}
	if err := s.reachBinding(r, p, a, c, &in.bindingInput); err != nil {
		return err
	}
	b, err := s.st.CreateBinding(r.Context(), store.Binding{
		ID: id.New("bnd"), AgentID: a.ID, ConnectionID: c.ID, Target: in.Target,
		Label: in.Label, Mode: in.Mode, Prompt: in.Prompt, Tools: in.Tools,
		CreatedBy: p.Email, CreatedByID: p.UserID,
	})
	if err = boundTwice(err, a); err != nil {
		return err
	}
	s.record(r.Context(), p, "binding.create", b.ID, bindingDetail(a, b))
	return writeJSON(w, http.StatusCreated, b)
}

// listBindings is what the organisation's agents are connected to, such as
// every chat and watched folder for the Triggers page. ?mode=chat,watch
// keeps those modes. Someone else's workspace is left out, as it is from
// the workspaces list.
func (s *Server) listBindings(w http.ResponseWriter, r *http.Request, p Principal) error {
	var modes []string
	if m := r.URL.Query().Get("mode"); m != "" {
		modes = strings.Split(m, ",")
	}
	all, err := s.st.OrgBindings(r.Context(), p.OrgID, modes)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": visibleBindings(p, all)})
}

// visibleBindings keeps the bindings of machines the caller may see.
func visibleBindings(p Principal, all []store.Binding) []store.Binding {
	seen := make([]store.Binding, 0, len(all))
	for _, b := range all {
		if seesMachine(p, b.AgentKind, b.AgentOwnerID) {
			seen = append(seen, b)
		}
	}
	return seen
}

// updateBinding changes where a binding points and what it does. Its
// connector stays: another connector is another binding. Of the modes, only
// read and write trade places, as both use the connector's tools.
func (s *Server) updateBinding(w http.ResponseWriter, r *http.Request, p Principal) error {
	b, a, err := s.editableBinding(r, p)
	if err != nil {
		return err
	}
	// What the request leaves out stays as it is; tools set to null are all
	// of them.
	in := bindingInput{Target: b.Target, Label: b.Label, Mode: b.Mode, Prompt: b.Prompt, Tools: b.Tools}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	// An inbox brings work, so it is not one of them.
	tools := func(mode string) bool { return mode == store.ModeRead || mode == store.ModeWrite }
	if in.Mode != b.Mode && (!tools(b.Mode) || !tools(in.Mode)) {
		return badRequest("only read and write can trade places; for another mode, disconnect it and connect it again")
	}
	c, err := s.loadConnection(r, p, b.ConnectionID)
	if err != nil {
		return err
	}
	if err := s.checkBinding(a, c, &in); err != nil {
		return err
	}
	// The service is asked again only about a new target.
	if in.Target != b.Target {
		if b.Mode == store.ModeChat && in.Target == store.AnyConversation {
			if err := s.repliesHere(r.Context(), p, b); err != nil {
				return err
			}
		}
		if err := s.reachBinding(r, p, a, c, &in); err != nil {
			return err
		}
	}
	b.Target, b.Label, b.Mode, b.Prompt, b.Tools = in.Target, in.Label, in.Mode, in.Prompt, in.Tools
	out, err := s.st.UpdateBinding(r.Context(), b)
	if err = boundTwice(err, a); err != nil {
		return err
	}
	s.record(r.Context(), p, "binding.update", out.ID, bindingDetail(a, out))
	return writeJSON(w, http.StatusOK, out)
}

// repliesHere refuses to turn a chat a schedule posts its results in into
// every chat, which names none to post in.
func (s *Server) repliesHere(ctx context.Context, p Principal, b store.Binding) error {
	schedules, err := s.st.Schedules(ctx, p.OrgID, b.AgentID)
	if err != nil {
		return err
	}
	for _, sc := range schedules {
		if sc.ReplyBindingID != nil && *sc.ReplyBindingID == b.ID {
			return badRequest("the schedule " + sc.Name + " posts its results there, so it needs one conversation, not every one")
		}
	}
	return nil
}

// boundTwice answers a binding that would point where another of the
// agent's does.
func boundTwice(err error, a store.Agent) error {
	return saved(err, "exists", a.Name+" is already connected there")
}

func bindingDetail(a store.Agent, b store.Binding) map[string]string {
	detail := map[string]string{"agent": a.Name, "connection": b.ConnectionName, "target": b.Target, "mode": b.Mode}
	if b.Tools != nil {
		detail["tools"] = strings.Join(b.Tools, ", ")
	}
	return detail
}

// checkBinding checks where and how a uses c, without asking the service,
// and tidies in: the target trimmed, and the tools in the kind's order.
func (s *Server) checkBinding(a store.Agent, c store.Connection, in *bindingInput) error {
	desc, _ := connectors.Describe(connectors.Kind(c.Kind))
	in.Target = strings.TrimSpace(in.Target)
	in.Label = trim(in.Label, 200)
	in.Prompt = trim(in.Prompt, 8<<10)
	// "*" is every chat a bot is in, or all an API connector reaches.
	anyAllowed := in.Mode == store.ModeChat || store.APIMode(in.Mode) && (desc.AnyTarget || desc.TargetLabel == "")
	// An API kind with nothing to narrow to reaches everything, and an app
	// has no conversations to name: the agent answers in all of them.
	if desc.API && desc.TargetLabel == "" || desc.App {
		in.Target = connectors.AnyTarget
	}
	modes := modesOf(desc)
	switch {
	case !slices.Contains([]string{
		store.ModeChat, store.ModeWatch, store.ModeFiles, store.ModeRepo, store.ModeRead, store.ModeWrite, store.ModeInbox,
	}, in.Mode):
		return badRequest("mode must be chat, watch, files, repo, read, write or inbox")
	case a.Kind == store.KindWorkspace && (in.Mode == store.ModeChat || in.Mode == store.ModeWatch || in.Mode == store.ModeInbox):
		// They give work, and a workspace takes none.
		return badRequest("a workspace takes no tasks, so it connects with files, repo, read or write")
	case len(modes) == 0:
		return badRequest(cmp.Or(desc.Label, c.Kind) + " cannot be added to an agent")
	case !slices.Contains(modes, in.Mode):
		return badRequest(desc.Label + " takes the mode " + orList(modes))
	case in.Target == "":
		return badRequest("name the " + lowerFirst(desc.TargetLabel))
	case in.Target == store.AnyConversation && !anyAllowed:
		return badRequest("name the " + lowerFirst(cmp.Or(desc.TargetLabel, "target")) + "; * is not allowed here")
	}
	var err error
	if in.Tools, err = pickTools(desc, in.Mode, in.Tools); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

// reachBinding checks in's target with the service, and puts it as the
// service names it. It also checks whether someone else's agent already
// listens there.
func (s *Server) reachBinding(r *http.Request, p Principal, a store.Agent, c store.Connection, in *bindingInput) error {
	desc, _ := connectors.Describe(connectors.Kind(c.Kind))
	// All agents answer through the same bot, so people cannot tell whose
	// agent picks up a message. A member may not join a conversation where
	// another person's agent already listens; an administrator decides that.
	// In an app, each agent is its own model, so people can tell.
	if in.Mode == store.ModeChat && !desc.App && !p.CanAdmin() {
		holders, err := s.st.ChatHolders(r.Context(), c.ID, in.Target)
		if err != nil {
			return err
		}
		if b, ok := heldByOther(holders, a); ok {
			return forbid(b.AgentName + " already listens there; ask an administrator to add " + a.Name + " too")
		}
	}
	// Checked now, so a typo, or credentials that cannot reach it, fail
	// here and not in the middle of a task. A connector people sign in to
	// works for whoever adds the channel, so they must have signed in; the
	// lookups check that too.
	switch {
	case in.Mode == store.ModeRepo:
		repo, err := s.disp.LookupRepo(r.Context(), c, in.Target, p.UserID)
		if err != nil {
			return badRequest(err.Error())
		}
		in.Target = repo.Path
	case store.APIMode(in.Mode):
		target, err := s.disp.LookupTarget(r.Context(), c, in.Target, p.UserID)
		if err != nil {
			return badRequest(err.Error())
		}
		in.Target = target
		if err := mayNameMailbox(p, desc, c, target); err != nil {
			return forbid(err.Error())
		}
	case in.Mode == store.ModeWatch || in.Mode == store.ModeFiles:
		if err := s.disp.LookupFolder(r.Context(), c, in.Target, p.UserID); err != nil {
			return badRequest(err.Error())
		}
	case c.PerUser:
		if _, err := s.disp.ConnFor(r.Context(), c, p.UserID); err != nil {
			return badRequest(err.Error())
		}
	}
	return nil
}

// modesOf are the modes a kind's connector takes.
func modesOf(d connectors.Descriptor) []string {
	var modes []string
	// An app, such as Open WebUI, is a chat too.
	if d.Chat || d.App {
		modes = append(modes, store.ModeChat)
	}
	if d.Files {
		modes = append(modes, store.ModeWatch, store.ModeFiles)
	}
	if d.Code {
		modes = append(modes, store.ModeRepo)
	}
	if d.API {
		modes = append(modes, store.ModeRead, store.ModeWrite)
	}
	if d.Inbox {
		modes = append(modes, store.ModeInbox)
	}
	return modes
}

// pickTools checks the tools a binding names against its kind's, and puts
// them in the kind's order. nil is all of them.
func pickTools(desc connectors.Descriptor, mode string, names []string) ([]string, error) {
	switch {
	case names == nil:
		return nil, nil
	case !store.APIMode(mode):
		return nil, errors.New("only the tools of a connector in the mode read or write can be chosen")
	case len(names) == 0:
		return nil, errors.New("choose at least one tool")
	}
	for _, n := range names {
		if !slices.ContainsFunc(desc.Tools, func(t connectors.Tool) bool { return t.Name == n }) {
			return nil, fmt.Errorf("%s has no tool called %s", desc.Label, n)
		}
	}
	var out []string
	for _, t := range desc.Tools {
		if !slices.Contains(names, t.Name) {
			continue
		}
		if t.Write && !store.Writes(mode) {
			return nil, fmt.Errorf("%s changes things, so it needs the mode write", t.Name)
		}
		out = append(out, t.Name)
	}
	return out, nil
}

// orList names the items as "a, b or c".
func orList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// lowerFirst puts a label mid-sentence: "Channel ID" reads "channel ID",
// and "API token" stays as it is.
func lowerFirst(s string) string {
	r := []rune(s)
	if len(r) < 2 || !unicode.IsUpper(r[0]) || !unicode.IsLower(r[1]) {
		return s
	}
	return string(unicode.ToLower(r[0])) + string(r[1:])
}

// mayNameMailbox stops a member from binding someone else's mailbox or
// meetings. A shared connector acts as anyone in the domain, so without this
// a member's agent could read the mail of anyone there.
func mayNameMailbox(p Principal, desc connectors.Descriptor, c store.Connection, target string) error {
	if !desc.Mailbox || c.PerUser || p.CanAdmin() || strings.EqualFold(target, p.Email) {
		return nil
	}
	return errors.New("only an administrator can connect an agent to someone else's mailbox or meetings")
}

// heldByOther returns a chat binding of an agent someone other than a's
// owner owns.
func heldByOther(holders []store.Binding, a store.Agent) (store.Binding, bool) {
	for _, b := range holders {
		if b.AgentOwnerID != a.OwnerID {
			return b, true
		}
	}
	return store.Binding{}, false
}

// editableBinding loads the binding the path names, and its agent, for
// someone who may change the agent.
func (s *Server) editableBinding(r *http.Request, p Principal) (store.Binding, store.Agent, error) {
	b, err := s.st.Binding(r.Context(), r.PathValue("id"))
	if err = found(err, b.OrgID == p.OrgID, "binding"); err != nil {
		return b, store.Agent{}, err
	}
	// Another's workspace is not found, as on its own routes; another's
	// agent is only forbidden.
	a, err := s.st.Agent(r.Context(), b.AgentID)
	if err = found(err, a.OrgID == p.OrgID && seesMachine(p, a.Kind, a.OwnerID), "binding"); err != nil {
		return b, a, err
	}
	if !canEdit(p, a) {
		return b, a, forbid("only " + a.OwnerEmail + " and administrators can change " + a.Name)
	}
	return b, a, nil
}

func (s *Server) deleteBinding(w http.ResponseWriter, r *http.Request, p Principal) error {
	b, _, err := s.editableBinding(r, p)
	if err != nil {
		return err
	}
	if err := s.st.DeleteBinding(r.Context(), b.ID); err != nil {
		return err
	}
	s.record(r.Context(), p, "binding.delete", b.ID, map[string]string{"target": b.Target})
	return noContent(w)
}
