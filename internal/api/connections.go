package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/id"
	"github.com/bespinian/keera-agents/internal/store"
)

// Connectors, called connections in the API, hold an organisation's
// credentials for a service, so only its administrators create and change
// them. Everyone sees their names, to connect their agents. A connector may
// instead let each person sign in with their own account: then its
// credentials are only the OAuth client's, and everyone may sign in.

type connectionView struct {
	store.Connection
	SecretsSet []string `json:"secrets_set"`
	WebhookURL string   `json:"webhook_url,omitempty"`
	// AppURL is the address to give an app that calls Keera Agents, such as
	// Open WebUI.
	AppURL   string `json:"app_url,omitempty"`
	Bindings int    `json:"bindings"`
	// Account is the caller's own sign-in, to a connector people sign in to.
	Account *store.Account `json:"account,omitempty"`
}

func (s *Server) view(c store.Connection, bindings int) connectionView {
	v := connectionView{Connection: c, SecretsSet: []string{}, Bindings: bindings}
	if secrets, err := s.disp.OpenSecrets(c); err == nil {
		for k, val := range secrets {
			if val != "" {
				v.SecretsSet = append(v.SecretsSet, k)
			}
		}
		slices.Sort(v.SecretsSet)
	}
	if d, ok := connectors.Describe(connectors.Kind(c.Kind)); ok && d.Chat {
		v.WebhookURL = s.disp.WebhookURL(c.ID)
	} else if ok && d.App {
		v.AppURL = s.disp.WebhookURL(c.ID) + "/v1"
	}
	return v
}

// connectionKinds lists the kinds, and the address a connector people sign
// in to registers with the service.
func (s *Server) connectionKinds(w http.ResponseWriter, _ *http.Request, _ Principal) error {
	return writeJSON(w, http.StatusOK, map[string]any{
		"data": connectors.Descriptors(), "callback_url": s.disp.AccountCallbackURL(),
	})
}

func (s *Server) listConnections(w http.ResponseWriter, r *http.Request, p Principal) error {
	list, err := s.st.Connections(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	counts, err := s.st.BindingCounts(r.Context(), p.OrgID)
	if err != nil {
		return err
	}
	accounts, err := s.st.UserAccounts(r.Context(), p.OrgID, p.UserID)
	if err != nil {
		return err
	}
	mine := make(map[string]*store.Account, len(accounts))
	for i := range accounts {
		mine[accounts[i].ConnectionID] = &accounts[i]
	}
	out := make([]connectionView, 0, len(list))
	for _, c := range list {
		v := s.view(c, counts[c.ID])
		if c.PerUser {
			v.Account = mine[c.ID]
		}
		out = append(out, v)
	}
	res := map[string]any{"data": out}
	// How the caller's last sign-in to a connector went, shown once.
	var signIn signInResult
	if s.readSealed(r, signInResultCookie, &signIn) {
		s.clearCookie(w, signInResultCookie, signInResultPath)
		res["sign_in_result"] = signIn
	}
	return writeJSON(w, http.StatusOK, res)
}

// getConnection is one connector, with where agents use it. Someone else's
// workspace is left out, as it is from the workspaces list.
func (s *Server) getConnection(w http.ResponseWriter, r *http.Request, p Principal) error {
	c, err := s.loadConnection(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	ctx := r.Context()
	all, err := s.st.ConnectionBindings(ctx, c.ID)
	if err != nil {
		return err
	}
	bindings := make([]store.Binding, 0, len(all))
	for _, b := range all {
		if seesMachine(p, b.AgentKind, b.AgentOwnerID) {
			bindings = append(bindings, b)
		}
	}
	v := s.view(c, len(all))
	if v.Account, err = s.ownAccount(ctx, p, c); err != nil {
		return err
	}
	// How the caller's sign-in to this connector went, shown once.
	var signIn *signInResult
	if res := (signInResult{}); s.readSealed(r, signInResultCookie, &res) && res.ConnectionID == c.ID {
		s.clearCookie(w, signInResultCookie, signInResultPath)
		signIn = &res
	}
	return writeJSON(w, http.StatusOK, struct {
		connectionView
		Uses         []store.Binding `json:"uses"`
		SignInResult *signInResult   `json:"sign_in_result,omitempty"`
	}{v, bindings, signIn})
}

type connectionInput struct {
	Kind    string            `json:"kind"`
	Name    *string           `json:"name"`
	Config  map[string]string `json:"config"`
	Secrets map[string]string `json:"secrets"`
	// PerUser lets each person sign in with their own account. It is
	// chosen when the connector is added, and kept.
	PerUser *bool `json:"per_user"`
}

// movedEndpoint returns the label of an endpoint field the form changes,
// such as a server's address, or "" if none.
func movedEndpoint(fields []connectors.Field, config, in map[string]string) string {
	moved := ""
	for _, f := range fields {
		if v, ok := in[f.Name]; ok && f.Endpoint && strings.TrimSpace(v) != config[f.Name] {
			moved = f.Label
		}
	}
	return moved
}

// fill splits a form into settings and secrets by the kind's fields, keeps
// secrets left empty, and checks the required ones. A saved secret is kept
// only while its endpoint stays the same. It returns the label of the
// endpoint that moved, or "".
func fill(d connectors.Descriptor, config, secrets, in map[string]string, inSecrets map[string]string) (string, error) {
	moved := movedEndpoint(d.Fields, config, in)
	for _, f := range d.Fields {
		if f.Secret {
			if v := strings.TrimSpace(inSecrets[f.Name]); v != "" {
				secrets[f.Name] = v
			} else if moved != "" && secrets[f.Name] != "" {
				return moved, errors.New("enter the " + lowerFirst(f.Label) + " again: the " + lowerFirst(moved) + " changed")
			}
			if f.Required && secrets[f.Name] == "" {
				return moved, errors.New(f.Label + " is required")
			}
			continue
		}
		if v, ok := in[f.Name]; ok {
			config[f.Name] = strings.TrimSpace(v)
		}
		if f.Required && config[f.Name] == "" {
			return moved, errors.New(f.Label + " is required")
		}
	}
	return moved, nil
}

// check asks the service whether the settings work, before they are saved.
func check(ctx context.Context, c connectors.Connection) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	a, ok := connectors.AdapterFor(c.Kind)
	if !ok {
		return errors.New("there is no kind of connector called " + string(c.Kind))
	}
	if c.PerUser {
		p, ok := connectors.PerUserFor(c.Kind)
		if !ok {
			return errors.New("this kind of connector does not let people sign in with their own accounts")
		}
		return p.CheckClient(ctx, c)
	}
	return a.Check(ctx, c)
}

func (s *Server) createConnection(w http.ResponseWriter, r *http.Request, p Principal) error {
	if !p.CanAdmin() {
		return forbid("only an administrator can connect a service")
	}
	var in connectionInput
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	d, ok := connectors.Describe(connectors.Kind(in.Kind))
	if !ok {
		return badRequest("there is no kind of connector called " + in.Kind)
	}
	perUser := in.PerUser != nil && *in.PerUser
	if perUser && d.SignIn == nil {
		return badRequest(d.Label + " does not let people sign in with their own accounts")
	}
	c := store.Connection{
		ID: id.New("con"), OrgID: p.OrgID, Kind: in.Kind, Name: d.Label, Config: map[string]string{},
		PerUser: perUser, CreatedBy: p.Email,
	}
	if _, err := s.prepare(r.Context(), d, &c, map[string]string{}, in); err != nil {
		return badRequest(err.Error())
	}
	out, err := s.st.CreateConnection(r.Context(), c)
	if err != nil {
		return err
	}
	s.record(r.Context(), p, "connection.create", out.ID, map[string]string{"kind": out.Kind, "name": out.Name})
	return writeJSON(w, http.StatusCreated, s.view(out, 0))
}

// prepare writes a form onto c, asks the service whether it works, and seals
// the secrets. secrets holds those already saved; a secret left empty keeps
// its value. It returns the label of the endpoint that moved, or "".
func (s *Server) prepare(ctx context.Context, d connectors.Descriptor, c *store.Connection, secrets map[string]string, in connectionInput) (string, error) {
	if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
		c.Name = trim(*in.Name, 100)
	}
	// A connector people sign in to holds only its OAuth client.
	if c.PerUser && d.SignIn != nil {
		d.Fields = d.SignIn.Fields
	}
	moved, err := fill(d, c.Config, secrets, in.Config, in.Secrets)
	if err != nil {
		return moved, err
	}
	if err := check(ctx, connectors.Connection{
		ID: c.ID, Kind: d.Kind, Config: c.Config, Secrets: secrets, PerUser: c.PerUser,
	}); err != nil {
		return moved, err
	}
	c.Secrets = s.disp.SealSecrets(c.ID, secrets)
	return moved, nil
}

// loadConnection finds a connector in the caller's organisation. Another
// organisation's is not found, not forbidden.
func (s *Server) loadConnection(r *http.Request, p Principal, id string) (store.Connection, error) {
	c, err := s.st.Connection(r.Context(), id)
	return c, found(err, c.OrgID == p.OrgID, "connector")
}

func (s *Server) adminConnection(r *http.Request, p Principal) (store.Connection, error) {
	c, err := s.loadConnection(r, p, r.PathValue("id"))
	if err != nil {
		return c, err
	}
	if !p.CanAdmin() {
		return c, forbid("only an administrator can change a connector")
	}
	return c, nil
}

func (s *Server) updateConnection(w http.ResponseWriter, r *http.Request, p Principal) error {
	c, err := s.adminConnection(r, p)
	if err != nil {
		return err
	}
	var in connectionInput
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	if in.Kind != "" && in.Kind != c.Kind {
		return badRequest("a connector keeps its kind; create a new one")
	}
	if in.PerUser != nil && *in.PerUser != c.PerUser {
		return badRequest("a connector cannot switch between a shared sign-in and each person's own; create a new one")
	}
	d, _ := connectors.Describe(connectors.Kind(c.Kind))
	secrets, err := s.disp.OpenSecrets(c)
	if err != nil {
		// Unreadable secrets, as after a changed secret key, are replaced.
		secrets = map[string]string{}
	}
	moved, err := s.prepare(r.Context(), d, &c, secrets, in)
	if err != nil {
		return badRequest(err.Error())
	}
	// People's tokens were given for the old server. Forgotten before the
	// new one is saved, so no call sends them there meanwhile.
	if c.PerUser && moved != "" {
		n, err := s.disp.ForgetSignIns(r.Context(), c.ID)
		if err != nil {
			return err
		}
		s.record(r.Context(), p, "connection.sign_ins_forgotten", c.ID, map[string]string{
			"name": c.Name, "count": strconv.FormatInt(n, 10),
		})
	}
	out, err := s.st.UpdateConnection(r.Context(), c)
	if err != nil {
		return err
	}
	s.record(r.Context(), p, "connection.update", out.ID, map[string]string{"name": out.Name})
	bindings, _ := s.st.ConnectionBindingCount(r.Context(), out.ID)
	v := s.view(out, bindings)
	// The change is saved: an account that cannot be read is left out.
	v.Account, _ = s.ownAccount(r.Context(), p, out)
	return writeJSON(w, http.StatusOK, v)
}

// ownAccount is the caller's own sign-in to a connector people sign in to,
// or nil.
func (s *Server) ownAccount(ctx context.Context, p Principal, c store.Connection) (*store.Account, error) {
	if !c.PerUser {
		return nil, nil
	}
	a, err := s.st.Account(ctx, c.ID, p.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request, p Principal) error {
	c, err := s.adminConnection(r, p)
	if err != nil {
		return err
	}
	if err := s.st.DeleteConnection(r.Context(), c.ID); err != nil {
		return err
	}
	s.record(r.Context(), p, "connection.delete", c.ID, map[string]string{"kind": c.Kind, "name": c.Name})
	return noContent(w)
}

func (s *Server) checkConnection(w http.ResponseWriter, r *http.Request, p Principal) error {
	c, err := s.adminConnection(r, p)
	if err != nil {
		return err
	}
	conn, err := s.disp.Conn(c)
	if err == nil {
		err = check(r.Context(), conn)
	}
	if err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// connectionFolders lists a folder, for choosing one to connect an agent to,
// as the caller when people sign in to the connector. A member sees folder
// names only: the connection may reach files they could not open
// themselves. Their agents can still read those files once connected to a
// folder.
func (s *Server) connectionFolders(w http.ResponseWriter, r *http.Request, p Principal) error {
	c, err := s.loadConnection(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	adapter, ok := connectors.FilesFor(connectors.Kind(c.Kind))
	if !ok {
		return badRequest(c.Name + " holds no files")
	}
	conn, err := s.disp.ConnFor(r.Context(), c, p.UserID)
	if err != nil {
		return badRequest(err.Error())
	}
	files, err := adapter.List(r.Context(), conn, r.URL.Query().Get("parent"))
	if err != nil {
		return badRequest(err.Error())
	}
	out := []connectors.File{}
	for _, f := range files {
		if f.Folder || p.CanAdmin() {
			out = append(out, f)
		}
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

// connectionChannels lists where a chat bot can post, for a picker: first
// the direct messages between the bot and whoever asks, then the channels
// the bot is in. Not finding the person is a notice, not a failure, since
// the channels are still useful.
func (s *Server) connectionChannels(w http.ResponseWriter, r *http.Request, p Principal) error {
	c, err := s.loadConnection(r, p, r.PathValue("id"))
	if err != nil {
		return err
	}
	adapter, ok := connectors.ChannelsFor(connectors.Kind(c.Kind))
	if !ok {
		return badRequest(c.Name + " cannot list its channels")
	}
	conn, err := s.disp.ConnFor(r.Context(), c, p.UserID)
	if err != nil {
		return badRequest(err.Error())
	}
	channels, err := adapter.Channels(r.Context(), conn)
	if err != nil {
		return badRequest(err.Error())
	}
	slices.SortFunc(channels, func(a, b connectors.Channel) int { return strings.Compare(a.Name, b.Name) })
	out := []connectors.Channel{}
	notice := ""
	if me, err := adapter.Direct(r.Context(), conn, p.Email); err != nil {
		notice = "Direct messages with you are not available: " + err.Error()
	} else {
		me.Name = "Direct messages with " + cmp.Or(p.Name, p.Email)
		out = append(out, me)
	}
	out = append(out, channels...)
	return writeJSON(w, http.StatusOK, map[string]any{"data": out, "notice": notice})
}
