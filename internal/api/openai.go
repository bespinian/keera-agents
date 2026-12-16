package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/dispatch"
	"github.com/bespinian/keera-agents/internal/gateway"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/store"
)

// People talk to their agents in Open WebUI, which calls Keera Agents as it
// calls any server of OpenAI's chat API, at an Open WebUI connector's
// address. The connector's key proves the request is from that app, and the
// app names the person in a header, as Slack names who wrote. Each agent
// connected to the connector, in the mode chat, is a model there, named as
// the agent, for the people who may give it work. A message is
// a chat task, as from Keera Chat, and the answer streams back while the
// agent works: its steps as reasoning, then the answer.
//
// The app keeps the chat and sends all of it with each message, so the
// agent gets the chat from the request, with people's edits and retries,
// and keeps no copy of its own. Its system messages come as a file: they
// hold the model's instructions set there, and may hold the text of
// attached files. What it adds after the message as calls of its own tools,
// such as memories, is left out.
// https://docs.keera.ch/use/agents/#open-webui

const (
	// pollEvery is how often a waiting request reads the task's progress.
	pollEvery = 500 * time.Millisecond
	// keepAliveEvery keeps a quiet stream open past proxies' idle timeouts
	// while the agent works.
	keepAliveEvery = 15 * time.Second
)

// Headers an Open WebUI connector sends, as its setup says: who is asking,
// and what for when it is not a chat message.
const (
	userHeader = "X-Keera-User"
	taskHeader = "X-Keera-Task"
)

// withConnector serves a request of Open WebUI, through an Open WebUI
// connector. The connector's key proves it is that app, and the app says
// who is asking, as a chat service says who wrote.
func (s *Server) withConnector(next handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An unknown connector answers as a wrong key, so ids cannot be
		// probed.
		wrong := func() {
			writeError(w, http.StatusUnauthorized, "invalid_api_key",
				"that key does not work: copy it again from the connector in Keera Agents")
		}
		c, err := s.st.Connection(r.Context(), r.PathValue("id"))
		if errors.Is(err, store.ErrNotFound) || (err == nil && c.Kind != string(connectors.OpenWebUI)) {
			wrong()
			return
		}
		if err != nil {
			s.answer(w, err)
			return
		}
		conn, err := s.disp.Conn(c)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "not_set_up", err.Error())
			return
		}
		key, _ := bearerToken(r)
		want := conn.Secrets["key"]
		if want == "" || subtle.ConstantTimeCompare([]byte(key), []byte(want)) != 1 {
			wrong()
			return
		}
		email := strings.TrimSpace(r.Header.Get(userHeader))
		if email == "" {
			writeError(w, http.StatusBadRequest, "no_user", "Open WebUI must say who is asking: "+
				"add the header "+userHeader+" with {{USER_EMAIL}} to its connection")
			return
		}
		u, err := s.people.get(r.Context(), c.OrgID+"\x00"+strings.ToLower(email),
			func(ctx context.Context, _ string) (gateway.User, error) {
				return s.gw.UserByEmail(ctx, c.OrgID, email)
			})
		if gateway.Gone(u, err) {
			writeError(w, http.StatusForbidden, "not_a_member",
				"agents take work only from people in this organisation, and "+email+" is not one of them")
			return
		}
		if err != nil {
			s.answer(w, gatewayErr(err))
			return
		}
		p := Principal{UserID: u.ID, Email: u.Email, Name: u.Name, OrgID: c.OrgID}
		if err := next(w, r, p); err != nil {
			s.answer(w, err)
		}
	})
}

// appBindings connect agents to the connector the request came through.
// withConnector checked that it is an Open WebUI one, which takes only
// the mode chat.
func (s *Server) appBindings(r *http.Request) ([]store.Binding, error) {
	return s.st.ConnectionBindings(r.Context(), r.PathValue("id"))
}

// openAIModels lists the agents connected to the connector that the caller
// may give work to, as models.
func (s *Server) openAIModels(w http.ResponseWriter, r *http.Request, p Principal) error {
	agents, err := s.givableAgents(r.Context(), p)
	if err != nil {
		return err
	}
	bs, err := s.appBindings(r)
	if err != nil {
		return err
	}
	agents = slices.DeleteFunc(agents, func(a store.Agent) bool {
		return !slices.ContainsFunc(bs, func(b store.Binding) bool { return b.AgentID == a.ID })
	})
	type model struct {
		ID          string `json:"id"`
		Object      string `json:"object"`
		Created     int64  `json:"created"`
		OwnedBy     string `json:"owned_by"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
	}
	out := []model{}
	for _, a := range agents {
		out = append(out, model{
			ID: a.Name, Object: "model", Created: a.CreatedAt.Unix(), OwnedBy: "keera-agents",
			Name: a.Name, Description: a.Description,
		})
	}
	return writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": out})
}

// chatRequest is the part of a chat completion request agents use. The rest,
// such as tools and temperature, is the agent's own to choose.
type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
}

type chatMessage struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	ToolCalls json.RawMessage `json:"tool_calls"`
}

// hidden is context Open WebUI adds after the person's message, as a tool
// call and its result: memories, its skills and the model's knowledge.
// They are Open WebUI's own tools, which agents do not have.
func (m chatMessage) hidden() bool {
	return m.Role == "tool" || (m.Role == "assistant" && len(m.ToolCalls) > 0 && string(m.ToolCalls) != "null")
}

// personsMessage is the index of the message the agent is to answer: the
// last, or the last before Open WebUI's hidden context.
func personsMessage(msgs []chatMessage) (int, error) {
	i := len(msgs) - 1
	for i >= 0 && msgs[i].hidden() {
		i--
	}
	switch {
	case len(msgs) == 0:
		return 0, badRequest("the request has no messages")
	case i < 0 || msgs[i].Role != "user":
		role := msgs[len(msgs)-1].Role
		if i >= 0 {
			role = msgs[i].Role
		}
		return 0, badRequest(fmt.Sprintf("the last message must be the person's, but its role is %q", role))
	}
	return i, nil
}

// roles is the order of the messages' roles, to log a request that is
// refused without logging what people wrote.
func roles(msgs []chatMessage) string {
	const most = 20
	var out []string
	if len(msgs) > most {
		out = append(out, fmt.Sprintf("(%d more)", len(msgs)-most))
		msgs = msgs[len(msgs)-most:]
	}
	for _, m := range msgs {
		r := m.Role
		if m.hidden() && r == "assistant" {
			r += "+tool_calls"
		}
		out = append(out, r)
	}
	return strings.Join(out, ",")
}

// read is the message's text and images. Content is a string, or parts of
// text and images; anything else is refused rather than lost.
func (m chatMessage) read() (text string, images []string, err error) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return "", nil, nil
	}
	if err := json.Unmarshal(m.Content, &text); err == nil {
		return text, nil, nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return "", nil, badRequest("a message's content must be text or a list of parts")
	}
	var texts []string
	for _, p := range parts {
		switch p.Type {
		case "text":
			texts = append(texts, p.Text)
		case "image_url":
			images = append(images, p.ImageURL.URL)
		default:
			return "", nil, badRequest("agents read text and images, not " + p.Type)
		}
	}
	return strings.Join(texts, "\n\n"), images, nil
}

func (s *Server) openAIChat(w http.ResponseWriter, r *http.Request, p Principal) error {
	var in chatRequest
	// Unknown fields are fine: apps send many the agent has no use for.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, protocol.MaxMessageBytes)).Decode(&in); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return refuse(http.StatusRequestEntityTooLarge, "too_large", "the chat is too large; start a new one")
		}
		return badRequest("the request is not valid: " + err.Error())
	}
	// Open WebUI asks the chat's model for titles, tags and follow-ups, and
	// names them in this header. Each would be a task for the agent.
	if r.Header.Get(taskHeader) != "" {
		return refuse(http.StatusBadRequest, "not_a_chat_message", "agents answer chat messages only; "+
			"for titles, tags and follow-ups, choose a model of Keera Gateway as Open WebUI's External Task Model")
	}
	var text string
	var images []string
	last, err := personsMessage(in.Messages)
	if err == nil {
		text, images, err = in.Messages[last].read()
	}
	if err != nil {
		// Only the roles: what people wrote stays out of the log.
		s.log.Info("refused a message from Open WebUI", "connector", r.PathValue("id"),
			"roles", roles(in.Messages), "error", err)
		return err
	}
	a, err := s.agentNamed(r, p, in.Model)
	if err != nil {
		return err
	}
	att := protocol.Attachments{Images: images}
	sys, err := systemText(in.Messages)
	if err != nil {
		return err
	}
	if sys != "" {
		att.Files = append(att.Files, protocol.File{Name: "Open WebUI system message", Text: sys})
	}
	if err := s.checkAttachments(r.Context(), p, a, att); err != nil {
		return err
	}
	history, err := chatHistory(in.Messages[:last])
	if err != nil {
		return err
	}
	t, err := s.disp.Submit(r.Context(), store.Task{
		OrgID: p.OrgID, AgentID: a.ID, Source: protocol.SourceChat,
		Origin:        store.Origin{Label: store.OpenWebUI},
		Prompt:        text,
		Context:       "A message from " + p.Email + " in Open WebUI. Your answer is shown there.",
		RequestedBy:   p.Email,
		RequestedByID: p.UserID,
		Attachments:   att,
		History:       history,
	})
	if err != nil {
		return submitErr(err)
	}
	c := completion{id: "chatcmpl-" + t.ID, model: in.Model, created: t.CreatedAt.Unix()}
	if in.Stream {
		s.streamAnswer(w, r, p, t, c)
		return nil
	}
	t, ok := s.follow(r.Context(), p, t, func(string) {}, func() {})
	if !ok {
		return nil
	}
	return writeJSON(w, http.StatusOK, map[string]any{
		"id": c.id, "object": "chat.completion", "created": c.created, "model": c.model,
		"choices": []map[string]any{{
			"index": 0, "finish_reason": "stop",
			"message": map[string]string{"role": "assistant", "content": dispatch.ResultText(t)},
		}},
	})
}

// agentNamed finds the agent a model names, by name or id, if it is
// connected to the connector and the caller may give it work now. One that
// is not connected is not there, as in the list of models.
func (s *Server) agentNamed(r *http.Request, p Principal, model string) (store.Agent, error) {
	bs, err := s.appBindings(r)
	if err != nil {
		return store.Agent{}, err
	}
	i := slices.IndexFunc(bs, func(b store.Binding) bool {
		return b.AgentID == model || strings.EqualFold(b.AgentName, model)
	})
	if i < 0 {
		return store.Agent{}, refuse(http.StatusNotFound, "model_not_found", "there is no agent "+model)
	}
	return s.givableAgent(r, p, bs[i].AgentID)
}

// systemText is the text of the chat's system messages. Open WebUI may put
// the text of attached files there, so it is kept, cut to the size of a
// file.
func systemText(msgs []chatMessage) (string, error) {
	var texts []string
	for _, m := range msgs {
		if m.Role != "system" {
			continue
		}
		text, _, err := m.read()
		if err != nil {
			return "", err
		}
		if text = strings.TrimSpace(text); text != "" {
			texts = append(texts, text)
		}
	}
	const more = "\n\n[cut here: the rest was too long]"
	return protocol.Cut(strings.Join(texts, "\n\n"), protocol.MaxFileBytes-len(more), more), nil
}

// chatHistory is the chat before the message, as the agent reads it: the
// people's messages and the answers, as text, the newest within the
// limits.
func chatHistory(msgs []chatMessage) ([]protocol.Turn, error) {
	var out []protocol.Turn
	size := 0
	for _, m := range slices.Backward(msgs) {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		text, images, err := m.read()
		if err != nil {
			return nil, err
		}
		if len(images) > 0 {
			text = strings.TrimSpace(text + fmt.Sprintf("\n\n[%d images, not kept in the history]", len(images)))
		}
		// Open WebUI keeps its hidden tool calls in the chat, as answers
		// without text.
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		if size+len(text) > protocol.MaxHistoryBytes || len(out) == protocol.MaxHistoryTurns {
			break
		}
		size += len(text)
		out = append(out, protocol.Turn{Role: m.Role, Content: text})
	}
	slices.Reverse(out)
	return out, nil
}

// completion names the answer to one request.
type completion struct {
	id, model string
	created   int64
}

// chunk is one event of a streamed answer.
func (c completion) chunk(delta map[string]string, finish any) []byte {
	b, _ := json.Marshal(map[string]any{
		"id": c.id, "object": "chat.completion.chunk", "created": c.created, "model": c.model,
		"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
	})
	return fmt.Appendf(nil, "data: %s\n\n", b)
}

// streamAnswer sends the agent's steps as reasoning while it works, and its
// answer at the end, as server-sent events.
func (s *Server) streamAnswer(w http.ResponseWriter, r *http.Request, p Principal, t store.Task, c completion) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	// Proxies such as nginx would hold the steps back.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(b []byte) {
		_, _ = w.Write(b)
		_ = rc.Flush()
	}
	send(c.chunk(map[string]string{"role": "assistant", "content": ""}, nil))
	t, ok := s.follow(r.Context(), p, t,
		func(text string) { send(c.chunk(map[string]string{"reasoning_content": text}, nil)) },
		func() { send([]byte(": keep-alive\n\n")) })
	if !ok {
		return
	}
	send(c.chunk(map[string]string{"content": dispatch.ResultText(t)}, nil))
	send(c.chunk(map[string]string{}, "stop"))
	send([]byte("data: [DONE]\n\n"))
}

// follow waits for the task to finish. It tells steps what the agent does,
// and calls keepAlive when it has been quiet a while. When the caller goes
// away first, such as on Open WebUI's stop button, the task is cancelled
// and follow reports false.
func (s *Server) follow(ctx context.Context, p Principal, t store.Task, steps func(string), keepAlive func()) (store.Task, bool) {
	var after int64
	// A message is an answer when the task ends after it, and a step when
	// more follows, so it is held until then.
	held := ""
	lastSent := time.Now()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			s.cancelGone(p, t)
			return t, false
		case <-tick.C:
		}
		events, err := s.st.Events(ctx, t.ID, after)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("could not read a task's steps", "task", t.ID, "error", err)
		}
		var b strings.Builder
		for _, e := range events {
			after = max(after, e.ID)
			switch e.Kind {
			case protocol.EventMessage:
				if held != "" {
					b.WriteString(held + "\n\n")
				}
				held = e.Text
			case protocol.EventToolCall:
				if held != "" {
					b.WriteString(held + "\n\n")
					held = ""
				}
				b.WriteString("- " + e.Text + "\n")
			}
		}
		if b.Len() > 0 {
			steps(b.String())
			lastSent = time.Now()
		} else if time.Since(lastSent) >= keepAliveEvery {
			keepAlive()
			lastSent = time.Now()
		}
		now, err := s.st.Task(ctx, t.ID)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Warn("could not read a task", "task", t.ID, "error", err)
			}
			continue
		}
		if now.Finished() {
			return now, true
		}
	}
}

// cancelGone cancels a task whose asker stopped waiting for it.
func (s *Server) cancelGone(p Principal, t store.Task) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := s.disp.Cancel(ctx, t, p.Email)
	if err != nil && !errors.Is(err, dispatch.ErrFinished) {
		s.log.Warn("could not cancel a task its asker left", "task", t.ID, "error", err)
	}
}
