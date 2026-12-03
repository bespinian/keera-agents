package dispatch

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/protocol"
	"github.com/bespinian/keera-agents/internal/store"
)

// Agents work in repositories with git, through the control plane's git
// proxy, and with these tools for issues and pull or merge requests. Both
// use the connection's token, or the token of the person the task is for,
// which never reaches the container, and both reach only the repositories
// an agent is bound to.

// cloneCommand clones a repository in an agent's container. It clones from
// the runtime's local proxy, which passes it on to the control plane.
func cloneCommand(b store.Binding) string {
	return fmt.Sprintf("git clone %s/%s/%s.git", protocol.GitProxyURL, b.ID, path.Base(b.Target))
}

func codeTools(bindings []store.Binding) []protocol.ToolSpec {
	list := bindingList(bindings, "Your repositories", func(b store.Binding) bool { return b.Mode == store.ModeRepo })
	if list == "" {
		return nil
	}
	kind := `"kind":{"type":"string","enum":["issue","change"],"description":"issue, or change for a pull or merge request. Defaults to issue."}`
	// One item needs its kind said: GitLab numbers issues and merge requests
	// apart, so issue 12 and merge request 12 are different things.
	itemKind := `"kind":{"type":"string","enum":["issue","change"],"description":"issue, or change for a pull or merge request."}`
	return []protocol.ToolSpec{
		{
			Name: "repo_list_issues",
			Description: "List issues, or pull or merge requests, in one of your repositories, newest change first. " +
				"Clone a repository with git to read and change its code. You may push only branches whose name " +
				"starts with " + protocol.BranchPrefix + "." + list,
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string","description":"A repository id from the list."},` + kind + `,
				"state":{"type":"string","enum":["open","closed","all"]}},
				"required":["repository"]}`),
		},
		{
			Name:        "repo_read_issue",
			Description: "Read an issue, or a pull or merge request, with its comments.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},"number":{"type":"integer"},` + itemKind + `},
				"required":["repository","number","kind"]}`),
		},
		{
			Name:        "repo_comment",
			Description: "Comment on an issue, or a pull or merge request, in Markdown.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},"number":{"type":"integer"},` + itemKind + `,
				"body":{"type":"string"}},
				"required":["repository","number","kind","body"]}`),
		},
		{
			Name: "repo_open_change",
			Description: "Open a pull request (GitHub) or merge request (GitLab) for a branch you pushed. " +
				"Say what you changed and why, and name the issue it fixes.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},
				"branch":{"type":"string","description":"The branch you pushed, starting with ` + protocol.BranchPrefix + `."},
				"base":{"type":"string","description":"The branch to merge into. Defaults to the repository's default branch."},
				"title":{"type":"string"},"body":{"type":"string"},
				"draft":{"type":"boolean","description":"Open it as a draft, for work that is not finished."}},
				"required":["repository","branch","title"]}`),
		},
		{
			Name:        "repo_create_issue",
			Description: "Open an issue, in Markdown, such as for a bug you found or work to follow.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},"title":{"type":"string"},"body":{"type":"string"},
				"labels":{"type":"array","items":{"type":"string"}},
				"assignees":{"type":"array","items":{"type":"string"},"description":"Usernames."}},
				"required":["repository","title"]}`),
		},
		{
			Name: "repo_update_issue",
			Description: "Change an issue, or a pull or merge request: close or reopen it, retitle it, change its text, " +
				"add or take off labels, or say who works on it. Leave out what stays the same.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},"number":{"type":"integer"},` + itemKind + `,
				"state":{"type":"string","enum":["open","closed"]},
				"title":{"type":"string"},"body":{"type":"string","description":"Replaces the text."},
				"add_labels":{"type":"array","items":{"type":"string"}},
				"remove_labels":{"type":"array","items":{"type":"string"}},
				"assignees":{"type":"array","items":{"type":"string"},"description":"Usernames; replaces who works on it. An empty list unassigns."}},
				"required":["repository","number","kind"]}`),
		},
		{
			Name: "repo_review",
			Description: "Review a pull or merge request: approve it, ask for changes, or comment, in Markdown. " +
				"No one may approve their own. GitLab cannot mark a review as asking for changes, so that is a comment there.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},"number":{"type":"integer"},
				"verdict":{"type":"string","enum":["approve","request_changes","comment"]},
				"body":{"type":"string","description":"What to change, or what you think. Needed unless you approve."}},
				"required":["repository","number","verdict"]}`),
		},
		{
			Name: "repo_checks",
			Description: "Read the CI of a branch or of a pull or merge request: each check or job, whether it passed, " +
				"and the end of a failed one's log, which says what went wrong.",
			Parameters: schema(`{"type":"object","properties":{
				"repository":{"type":"string"},
				"branch":{"type":"string","description":"A branch, such as main or one you pushed."},
				"number":{"type":"integer","description":"A pull or merge request's number, instead of a branch."}},
				"required":["repository"]}`),
		},
	}
}

// LookupRepo checks a connection reaches a repository and may push to it,
// as userID, who is binding it, when people sign in to it.
func (d *Dispatcher) LookupRepo(ctx context.Context, c store.Connection, target, userID string) (connectors.Repo, error) {
	adapter, ok := connectors.CodeFor(connectors.Kind(c.Kind))
	if !ok {
		return connectors.Repo{}, fmt.Errorf("no code host for %s", c.Kind)
	}
	conn, err := d.ConnFor(ctx, c, userID)
	if err != nil {
		return connectors.Repo{}, err
	}
	return adapter.Repo(ctx, conn, target)
}

// repo returns the agent's repository binding, its adapter and its
// connection, for task t.
func (d *Dispatcher) repo(ctx context.Context, a store.Agent, t store.Task, bindingID string) (store.Binding, connectors.Code, connectors.Connection, error) {
	return bound(ctx, d, a, t, bindingID, "repositories", connectors.CodeFor, store.ModeRepo)
}

// GitRemote is where the git proxy sends an agent's request for one of its
// repositories, during task t, with the credentials to add.
func (d *Dispatcher) GitRemote(ctx context.Context, a store.Agent, t store.Task, bindingID string) (connectors.Remote, error) {
	b, adapter, conn, err := d.repo(ctx, a, t, bindingID)
	if err != nil {
		return connectors.Remote{}, err
	}
	return adapter.Remote(ctx, conn, b.Target)
}

func isChange(kind string) (bool, error) {
	switch kind {
	case "", "issue":
		return false, nil
	case "change":
		return true, nil
	}
	return false, fmt.Errorf("kind must be issue or change, not %q", kind)
}

// issueState checks a state for Issues, which takes open, closed or all.
func issueState(state string) (string, error) {
	switch state {
	case "":
		return "open", nil
	case "open", "closed", "all":
		return state, nil
	}
	return "", fmt.Errorf("state must be open, closed or all, not %q", state)
}

func (d *Dispatcher) toolRepoList(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	change, err := isChange(in.Kind)
	if err != nil {
		return nil, err
	}
	state, err := issueState(in.State)
	if err != nil {
		return nil, err
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	return adapter.Issues(ctx, conn, b.Target, state, change)
}

// itemKind reads the kind of one issue or change, which must be said.
func itemKind(kind string) (bool, error) {
	if kind == "" {
		return false, errors.New("give kind: issue, or change for a pull or merge request")
	}
	return isChange(kind)
}

func (d *Dispatcher) toolRepoRead(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	change, err := itemKind(in.Kind)
	if err != nil {
		return nil, err
	}
	if in.Number < 1 {
		return nil, errors.New("give the number of the issue or change")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	return adapter.Issue(ctx, conn, b.Target, in.Number, change)
}

func (d *Dispatcher) toolRepoComment(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	change, err := itemKind(in.Kind)
	if err != nil {
		return nil, err
	}
	body := value(in.Body)
	if in.Number < 1 || body == "" {
		return nil, errors.New("give the number of the issue or change, and the comment")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	if err := adapter.Comment(ctx, conn, b.Target, in.Number, change, body); err != nil {
		return nil, err
	}
	return "commented", nil
}

func (d *Dispatcher) toolRepoCreateIssue(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	if value(in.Title) == "" {
		return nil, errors.New("give the issue a title")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	return adapter.CreateIssue(ctx, conn, b.Target, connectors.IssueEdit{
		Title: in.Title, Body: in.Body, AddLabels: in.Labels, Assignees: in.Assignees,
	})
}

func (d *Dispatcher) toolRepoUpdateIssue(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	change, err := itemKind(in.Kind)
	if err != nil {
		return nil, err
	}
	if in.Number < 1 {
		return nil, errors.New("give the number of the issue or change")
	}
	if in.State != "" && in.State != "open" && in.State != "closed" {
		return nil, fmt.Errorf("state must be open or closed, not %q", in.State)
	}
	e := connectors.IssueEdit{
		Title: in.Title, Body: in.Body, State: in.State,
		AddLabels: in.AddLabels, RemoveLabels: in.RemoveLabels, Assignees: in.Assignees,
	}
	if e.Title == nil && e.Body == nil && e.State == "" && len(e.AddLabels) == 0 && len(e.RemoveLabels) == 0 && e.Assignees == nil {
		return nil, errors.New("give something to change")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	return adapter.EditIssue(ctx, conn, b.Target, in.Number, change, e)
}

func (d *Dispatcher) toolRepoReview(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	if in.Number < 1 {
		return nil, errors.New("give the number of the pull or merge request")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	if err := adapter.Review(ctx, conn, b.Target, in.Number, in.Verdict, value(in.Body)); err != nil {
		return nil, err
	}
	return "reviewed: " + in.Verdict, nil
}

func (d *Dispatcher) toolRepoChecks(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	if (in.Branch == "") == (in.Number < 1) {
		return nil, errors.New("give a branch or the number of a pull or merge request")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	return adapter.Checks(ctx, conn, b.Target, in.Branch, in.Number)
}

func (d *Dispatcher) toolRepoOpenChange(ctx context.Context, a store.Agent, t store.Task, in toolArgs) (any, error) {
	c := connectors.Change{
		Branch: in.Branch, Base: in.Base, Title: value(in.Title), Body: value(in.Body), Draft: in.Draft,
	}
	if !strings.HasPrefix(c.Branch, protocol.BranchPrefix) {
		return nil, fmt.Errorf("you may only push branches starting with %s, so the change must come from one", protocol.BranchPrefix)
	}
	if c.Title == "" {
		return nil, errors.New("give the change a title")
	}
	b, adapter, conn, err := d.repo(ctx, a, t, in.Repo)
	if err != nil {
		return nil, err
	}
	if c.Base == "" {
		repo, err := adapter.Repo(ctx, conn, b.Target)
		if err != nil {
			return nil, err
		}
		c.Base = repo.DefaultBranch
	}
	return adapter.OpenChange(ctx, conn, b.Target, c)
}
