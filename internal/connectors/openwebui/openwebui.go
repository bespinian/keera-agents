// Package openwebui lets people talk to their agents in Open WebUI. Open
// WebUI calls Keera Agents as it calls any model server, with the key set
// here, and names the person in a header; the control plane serves it, see
// internal/api/openai.go. There is nothing to call on Open WebUI's side.
package openwebui

import (
	"context"
	"errors"

	"github.com/bespinian/keera-agents/internal/connectors"
)

// MinKeyLength keeps the key hard to guess: whoever holds it can talk to
// agents as anyone in the organisation.
const MinKeyLength = 32

var _ connectors.Adapter = (*Adapter)(nil)

type Adapter struct{}

func New(connectors.Options) *Adapter { return &Adapter{} }

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.OpenWebUI,
		Label:    "Open WebUI",
		Vendor:   "Open WebUI",
		Category: "Chat",
		Summary:  "People talk to agents in Open WebUI, where each connected agent shows as a model.",
		App:      true,
		Fields: []connectors.Field{
			{
				Name: "key", Label: "API key", Secret: true, Required: true,
				Help: "A random key of at least 32 characters, such as from 'openssl rand -hex 32'. " +
					"Open WebUI sends it with every request.",
			},
		},
		Setup: "1. In Open WebUI, open **Admin Panel → Settings → Connections** and add an " +
			"**OpenAI API** connection.\n" +
			"2. Enter {url} as its **URL**, and the API key above as its **Key**.\n" +
			"3. Turn on **Advanced**, and under **Headers** enter " +
			"`{\"X-Keera-User\": \"{{USER_EMAIL}}\", \"X-Keera-Task\": \"{{TASK}}\"}`. " +
			"The first says who is asking, so each agent's access rule applies to them.\n" +
			"4. Under **Admin Panel → Settings → Interface**, choose a model of Keera Gateway as the **External Task Model**: " +
			"agents do not write titles, tags or follow-ups.\n" +
			"5. Let people sign in to Open WebUI only with your company's sign-in, or only with accounts " +
			"you create. Keera trusts the email address Open WebUI sends.\n" +
			"6. On each agent's **Connectors** tab, add this connector in the mode **Chat**. " +
			"The agent then shows in Open WebUI to the people who may give it work.\n" +
			"7. Under **Admin Panel → Settings → Models**, edit each agent and, under **Capabilities**, turn on " +
			"**Preload files** (in older versions **File Context**). Open WebUI then sends the text of attached files, " +
			"such as PDFs: agents cannot use Open WebUI's tools to read them.",
	}
}

// Check has nothing to ask Open WebUI: it calls Keera Agents, not the other
// way round.
func (a *Adapter) Check(_ context.Context, conn connectors.Connection) error {
	if len(conn.Secrets["key"]) < MinKeyLength {
		return errors.New("the key must be at least 32 characters, such as from 'openssl rand -hex 32'")
	}
	return nil
}
