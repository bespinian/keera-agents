// Package outlookcalendar lets agents read and keep the calendar of one
// Exchange Online mailbox, through Microsoft Graph. Its mail is the outlook
// connector, so an agent may have one without the other.
//
// Endpoints:
//   - "login": Microsoft Entra, default https://login.microsoftonline.com
//   - "graph": Microsoft Graph, default https://graph.microsoft.com/v1.0
package outlookcalendar

import (
	"context"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/exchange"
	"github.com/bespinian/keera-agents/internal/connectors/internal/microsoft"
	"github.com/bespinian/keera-agents/internal/connectors/internal/oauth"
)

type Adapter struct {
	box *exchange.Client
	apitool.Set
	oauth.Accounts
}

func New(opts connectors.Options) *Adapter {
	a := &Adapter{box: exchange.NewClient(opts)}
	a.Set = a.toolSet()
	a.Accounts = a.box.Auth.Accounts([]string{
		"https://graph.microsoft.com/Calendars.ReadWrite", "https://graph.microsoft.com/Calendars.ReadWrite.Shared",
	}, "`Calendars.ReadWrite`, and `Calendars.ReadWrite.Shared` for calendars others share")
	return a
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.OutlookCalendar,
		Label:    "Outlook Calendar",
		Vendor:   "Microsoft",
		Category: "Email and calendar",
		Summary:  "Agents read and keep the calendar of an Exchange Online mailbox, and invite people to Teams meetings.",
		Fields:   microsoft.Fields(),
		Setup: "1. In Microsoft Entra, " + microsoft.RegisterApp + " and create a client secret. " +
			"Grant it no Graph permissions there: they would reach every mailbox in your tenant.\n" +
			"2. In Exchange Online PowerShell, use [RBAC for Applications](https://learn.microsoft.com/exchange/permissions-exo/application-rbac): " +
			"run `New-ServicePrincipal` with the IDs from the app's page under **Enterprise applications**, " +
			"create a management scope for the agents' mailboxes, and assign the app the role " +
			"`Application Calendars.ReadWrite` in that scope. It can take two hours to apply.\n" +
			"3. On each agent's **Connectors** tab, add this connector with one mailbox, ideally one made for the agent.",
		TargetLabel: "Mailbox",
		TargetHelp:  exchange.TargetHelp,
		Mailbox:     true,
	}
}

func (a *Adapter) Check(ctx context.Context, conn connectors.Connection) error {
	return a.box.Check(ctx, conn)
}

func (a *Adapter) Target(ctx context.Context, conn connectors.Connection, target string) (string, error) {
	return a.box.Target(ctx, conn, target, "/calendar", "Calendars.ReadWrite")
}
