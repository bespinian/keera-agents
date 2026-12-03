package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// userIDs are the ids of the users with these usernames, which GitLab
// assigns by.
func (a *Adapter) userIDs(ctx context.Context, s settings, names []string) ([]int, error) {
	ids := []int{}
	for _, n := range names {
		var users []struct {
			ID int `json:"id"`
		}
		n = strings.TrimPrefix(strings.TrimSpace(n), "@")
		if err := a.call(ctx, s, http.MethodGet, "/users?username="+url.QueryEscape(n), nil, &users); err != nil {
			return nil, err
		}
		if len(users) == 0 {
			return nil, fmt.Errorf("GitLab has no user %s", web.Short(n, 80))
		}
		ids = append(ids, users[0].ID)
	}
	return ids, nil
}

func (a *Adapter) CreateIssue(ctx context.Context, conn connectors.Connection, path string, e connectors.IssueEdit) (connectors.Issue, error) {
	s, path, err := a.open(conn, path)
	if err != nil {
		return connectors.Issue{}, err
	}
	if e.Title == nil || strings.TrimSpace(*e.Title) == "" {
		return connectors.Issue{}, errors.New("give the issue a title")
	}
	body := map[string]any{"title": *e.Title, "labels": strings.Join(e.AddLabels, ",")}
	if e.Body != nil {
		body["description"] = *e.Body
	}
	if e.Assignees != nil {
		ids, err := a.userIDs(ctx, s, *e.Assignees)
		if err != nil {
			return connectors.Issue{}, err
		}
		body["assignee_ids"] = ids
	}
	var i issue
	if err := a.call(ctx, s, http.MethodPost, project(path)+"/issues", body, &i); err != nil {
		return connectors.Issue{}, err
	}
	return i.view(false).Brief(), nil
}

func (a *Adapter) EditIssue(ctx context.Context, conn connectors.Connection, path string, number int, change bool, e connectors.IssueEdit) (connectors.Issue, error) {
	s, path, err := a.open(conn, path)
	if err != nil {
		return connectors.Issue{}, err
	}
	body := map[string]any{}
	if e.Title != nil {
		body["title"] = *e.Title
	}
	if e.Body != nil {
		body["description"] = *e.Body
	}
	switch e.State {
	case "closed":
		body["state_event"] = "close"
	case "open":
		body["state_event"] = "reopen"
	}
	if len(e.AddLabels) > 0 {
		body["add_labels"] = strings.Join(e.AddLabels, ",")
	}
	if len(e.RemoveLabels) > 0 {
		body["remove_labels"] = strings.Join(e.RemoveLabels, ",")
	}
	if e.Assignees != nil {
		ids, err := a.userIDs(ctx, s, *e.Assignees)
		if err != nil {
			return connectors.Issue{}, err
		}
		body["assignee_ids"] = ids
	}
	var i issue
	if err := a.call(ctx, s, http.MethodPut, project(path)+kindOf(change)+"/"+strconv.Itoa(number), body, &i); err != nil {
		return connectors.Issue{}, err
	}
	return i.view(change).Brief(), nil
}

// Review approves a merge request, or comments on it. GitLab has no way to
// ask for changes but to say so, so request_changes is a comment.
func (a *Adapter) Review(ctx context.Context, conn connectors.Connection, path string, number int, verdict, body string) error {
	s, path, err := a.open(conn, path)
	if err != nil {
		return err
	}
	mr := project(path) + "/merge_requests/" + strconv.Itoa(number)
	switch verdict {
	case "approve":
		err := a.call(ctx, s, http.MethodPost, mr+"/approve", nil, nil)
		if web.Status(err) == http.StatusUnauthorized || web.Status(err) == http.StatusForbidden {
			return fmt.Errorf("GitLab refused the approval; the author may not approve their own merge request, and some projects need a set approver (%w)", err)
		}
		if err != nil || strings.TrimSpace(body) == "" {
			return err
		}
	case "request_changes", "comment":
		if strings.TrimSpace(body) == "" {
			return errors.New("say what to change, or what you think, in the body")
		}
	default:
		return errors.New("verdict is approve, request_changes or comment")
	}
	return a.call(ctx, s, http.MethodPost, mr+"/notes", map[string]string{"body": body}, nil)
}

type pipeline struct {
	ID     int    `json:"id"`
	SHA    string `json:"sha"`
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

func (a *Adapter) Checks(ctx context.Context, conn connectors.Connection, path, branch string, change int) (connectors.Checks, error) {
	s, path, err := a.open(conn, path)
	if err != nil {
		return connectors.Checks{}, err
	}
	var p *pipeline
	if change > 0 {
		var mr struct {
			HeadPipeline *pipeline `json:"head_pipeline"`
			SHA          string    `json:"sha"`
		}
		if err := a.call(ctx, s, http.MethodGet, project(path)+"/merge_requests/"+strconv.Itoa(change), nil, &mr); err != nil {
			return connectors.Checks{}, err
		}
		if p = mr.HeadPipeline; p == nil {
			return connectors.Checks{Commit: mr.SHA, State: "none", Checks: []connectors.Check{}}, nil
		}
	} else {
		if strings.TrimSpace(branch) == "" {
			return connectors.Checks{}, errors.New("give a branch, or the number of a merge request")
		}
		var list []pipeline
		q := url.Values{"ref": {branch}, "per_page": {"1"}, "order_by": {"id"}, "sort": {"desc"}}
		if err := a.call(ctx, s, http.MethodGet, project(path)+"/pipelines?"+q.Encode(), nil, &list); err != nil {
			return connectors.Checks{}, err
		}
		if len(list) == 0 {
			return connectors.Checks{State: "none", Checks: []connectors.Check{}}, nil
		}
		p = &list[0]
	}
	var jobs []struct {
		ID           int    `json:"id"`
		Name         string `json:"name"`
		Stage        string `json:"stage"`
		Status       string `json:"status"`
		WebURL       string `json:"web_url"`
		AllowFailure bool   `json:"allow_failure"`
	}
	if err := a.call(ctx, s, http.MethodGet, project(path)+"/pipelines/"+strconv.Itoa(p.ID)+"/jobs?per_page=100", nil, &jobs); err != nil {
		return connectors.Checks{}, err
	}
	out := connectors.Checks{Commit: p.SHA, Checks: []connectors.Check{}}
	logs := 0
	for _, j := range jobs {
		c := connectors.Check{Name: j.Stage + ": " + j.Name, URL: j.WebURL, State: jobState(j.Status, j.AllowFailure)}
		if c.State == "failure" && logs < connectors.MaxFailedLogs {
			if log, err := a.trace(ctx, s, path, j.ID); err == nil {
				c.Log, logs = log, logs+1
			}
		}
		out.Checks = append(out.Checks, c)
	}
	out.State = connectors.Overall(out.Checks)
	return out, nil
}

// jobState is a job's state as the tools say it. A job allowed to fail
// does not fail its pipeline.
func jobState(status string, allowFailure bool) string {
	switch status {
	case "success", "skipped", "manual":
		return "success"
	case "failed", "canceled":
		if allowFailure {
			return "success"
		}
		return "failure"
	}
	return "pending"
}

// sections are GitLab's markers of a log's collapsible parts.
var sections = regexp.MustCompile(`section_(start|end):[0-9]+:[A-Za-z0-9_.-]+`)

// trace is the end of a job's log.
func (a *Adapter) trace(ctx context.Context, s settings, path string, job int) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/api/v4"+project(path)+"/jobs/"+strconv.Itoa(job)+"/trace", nil)
	if err != nil {
		return "", err
	}
	if s.person {
		req.Header.Set("Authorization", "Bearer "+s.token)
	} else {
		req.Header.Set("PRIVATE-TOKEN", s.token)
	}
	resp, err := a.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("no log: %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", err
	}
	return connectors.LogTail(sections.ReplaceAll(b, nil)), nil
}
