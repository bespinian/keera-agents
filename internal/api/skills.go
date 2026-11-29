package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bespinian/keera-agents/internal/id"
	"github.com/bespinian/keera-agents/internal/skill"
	"github.com/bespinian/keera-agents/internal/store"
)

// Skills belong to the organisation. Everyone in it reads them and gives
// them to agents they may change. A skill changes how every agent with it
// works, so only its creator and administrators change it.

// skillView is a skill as the panel shows it.
type skillView struct {
	store.Skill
	CanEdit bool `json:"can_edit"`
	// Users are the agents it is given to, and the workspaces the caller may
	// see. UsedBy counts all of them.
	Users  []store.SkillUser `json:"users"`
	UsedBy int               `json:"used_by"`
}

func canEditSkill(p Principal, k store.Skill) bool { return k.CreatedByID == p.UserID || p.CanAdmin() }

func viewSkill(p Principal, k store.Skill) skillView {
	v := skillView{Skill: k, CanEdit: canEditSkill(p, k), Users: []store.SkillUser{}, UsedBy: len(k.Users)}
	for _, u := range k.Users {
		// Another member's workspace is private, as on its own routes.
		if u.Kind == store.KindAgent || u.OwnerID == p.UserID || p.CanAdmin() {
			v.Users = append(v.Users, u)
		}
	}
	return v
}

func (s *Server) listSkills(w http.ResponseWriter, r *http.Request, p Principal) error {
	list, err := s.st.Skills(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	out := make([]skillView, 0, len(list))
	for _, k := range list {
		out = append(out, viewSkill(p, k))
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Server) loadSkill(r *http.Request, p Principal, skillID string) (store.Skill, error) {
	k, err := s.st.Skill(r.Context(), skillID)
	return k, found(err, k.OrgID == p.OrgID, "skill")
}

func (s *Server) editableSkill(r *http.Request, p Principal, skillID string) (store.Skill, error) {
	k, err := s.loadSkill(r, p, skillID)
	if err == nil && !canEditSkill(p, k) {
		return k, forbid("only " + k.CreatedBy + " and administrators can change the skill " + k.Name)
	}
	return k, err
}

func (s *Server) getSkill(w http.ResponseWriter, r *http.Request, p Principal) error {
	k, err := s.loadSkill(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, viewSkill(p, k))
}

// skillInput is what a skill is created or changed with. A PATCH changes
// only what it gives; files replace all the skill's files.
type skillInput struct {
	Name        *string            `json:"name"`
	Description *string            `json:"description"`
	Body        *string            `json:"body"`
	Files       *map[string]string `json:"files"`
}

// maxSkillRequest bounds a request with a whole skill: its body and files,
// and in an upload the zip as base64.
const maxSkillRequest = 2 << 20

func applySkill(k *store.Skill, in skillInput) error {
	if in.Name != nil {
		k.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		k.Description = strings.TrimSpace(*in.Description)
	}
	if in.Body != nil {
		k.Body = strings.TrimSpace(*in.Body)
	}
	if in.Files != nil {
		k.Files = *in.Files
	}
	return skill.Skill{Name: k.Name, Description: k.Description, Body: k.Body, Files: k.Files}.Check()
}

func skillTaken(name string) string {
	return "another skill in this organisation is called " + name
}

func (s *Server) createSkill(w http.ResponseWriter, r *http.Request, p Principal) error {
	var in skillInput
	if err := readJSONUpTo(w, r, &in, maxSkillRequest); err != nil {
		return err
	}
	k := store.Skill{ID: id.New("skl"), OrgID: p.OrgID, CreatedBy: p.Email, CreatedByID: p.UserID}
	if err := applySkill(&k, in); err != nil {
		return badRequest(err.Error())
	}
	out, err := s.st.CreateSkill(r.Context(), k)
	if err = saved(err, "name_taken", skillTaken(k.Name)); err != nil {
		return err
	}
	s.record(r.Context(), p, "skill.create", out.ID, map[string]string{"name": out.Name})
	return writeJSON(w, http.StatusCreated, viewSkill(p, out))
}

func (s *Server) updateSkill(w http.ResponseWriter, r *http.Request, p Principal) error {
	k, err := s.editableSkill(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	var in skillInput
	if err := readJSONUpTo(w, r, &in, maxSkillRequest); err != nil {
		return err
	}
	if err := applySkill(&k, in); err != nil {
		return badRequest(err.Error())
	}
	// Agents with it read the new one at their next task, workspaces within
	// minutes.
	k.UpdatedBy = p.Email
	out, err := s.st.UpdateSkill(r.Context(), k)
	if err = saved(err, "name_taken", skillTaken(k.Name)); err != nil {
		return err
	}
	s.record(r.Context(), p, "skill.update", out.ID, map[string]string{"name": out.Name})
	return writeJSON(w, http.StatusOK, viewSkill(p, out))
}

// parseSkill reads an uploaded SKILL.md, or a zip of a skill's folder, and
// answers what it holds. It saves nothing: the panel saves the result as it
// saves a skill typed in, so the same checks and audit entries apply.
func (s *Server) parseSkill(w http.ResponseWriter, r *http.Request, _ Principal) error {
	var in struct {
		File []byte `json:"file"`
	}
	if err := readJSONUpTo(w, r, &in, maxSkillRequest); err != nil {
		return err
	}
	if len(in.File) == 0 {
		return badRequest("choose a SKILL.md, or a zip of a skill's folder")
	}
	k, err := skill.Read(in.File)
	if err == nil {
		err = k.Check()
	}
	if err != nil {
		return badRequest(err.Error())
	}
	// Always a map: saved with no files, a new version of a skill drops
	// the old version's.
	if k.Files == nil {
		k.Files = map[string]string{}
	}
	return writeJSON(w, http.StatusOK, skillInput{Name: &k.Name, Description: &k.Description, Body: &k.Body, Files: &k.Files})
}

// downloadSkill answers a zip of the skill's folder, as pi, Cline and Claude
// read it.
func (s *Server) downloadSkill(w http.ResponseWriter, r *http.Request, p Principal) error {
	k, err := s.loadSkill(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	raw, err := skill.Zip(skill.Skill{Name: k.Name, Description: k.Description, Body: k.Body, Files: k.Files})
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/zip")
	// The name is lowercase letters, digits and hyphens only.
	w.Header().Set("Content-Disposition", `attachment; filename="`+k.Name+`.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
	return nil
}

func (s *Server) deleteSkill(w http.ResponseWriter, r *http.Request, p Principal) error {
	k, err := s.editableSkill(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := s.st.DeleteSkill(r.Context(), k.ID); err != nil {
		return err
	}
	s.record(r.Context(), p, "skill.delete", k.ID, map[string]string{"name": k.Name})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// maxAgentSkills bounds the skills of one agent: each adds a line to every
// task's prompt.
const maxAgentSkills = 50

// setAgentSkills gives an agent exactly the skills listed.
func (s *Server) setAgentSkills(w http.ResponseWriter, r *http.Request, p Principal) error {
	a, err := s.editableAgent(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	return s.giveSkills(w, r, p, a)
}

func (s *Server) setWorkspaceSkills(w http.ResponseWriter, r *http.Request, p Principal) error {
	a, err := s.workspaceRef(r, p)
	if err != nil {
		return err
	}
	return s.giveSkills(w, r, p, a)
}

// giveSkills gives an agent or a workspace exactly the skills listed, and
// answers them.
func (s *Server) giveSkills(w http.ResponseWriter, r *http.Request, p Principal, a store.Agent) error {
	var in struct {
		Skills []string `json:"skills"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	ids, names, err := s.checkSkills(r.Context(), p, in.Skills)
	if err != nil {
		return err
	}
	if err := s.st.SetAgentSkills(r.Context(), a.ID, ids); err != nil {
		return err
	}
	s.record(r.Context(), p, a.Kind+".skills", a.ID, map[string]any{"name": a.Name, "skills": names})
	out, err := s.st.AgentSkills(r.Context(), a.ID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// checkSkills finds the skills listed in the caller's organisation, without
// repeats, and returns their ids and names.
func (s *Server) checkSkills(ctx context.Context, p Principal, list []string) (ids, names []string, err error) {
	all, err := s.st.Skills(ctx, p.OrgID)
	if err != nil {
		return nil, nil, err
	}
	ids, names = []string{}, []string{}
	for _, skillID := range list {
		i := slices.IndexFunc(all, func(k store.Skill) bool { return k.ID == skillID })
		if i < 0 {
			return nil, nil, badRequest("there is no such skill")
		}
		if !slices.Contains(ids, skillID) {
			ids, names = append(ids, skillID), append(names, all[i].Name)
		}
	}
	if len(ids) > maxAgentSkills {
		return nil, nil, badRequest(fmt.Sprintf("give it at most %d skills", maxAgentSkills))
	}
	return ids, names, nil
}
