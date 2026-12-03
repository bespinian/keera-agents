package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

func (a *Adapter) CreateIssue(ctx context.Context, conn connectors.Connection, path string, e connectors.IssueEdit) (connectors.Issue, error) {
	s, path, err := a.open(conn, path)
	if err != nil {
		return connectors.Issue{}, err
	}
	if e.Title == nil || strings.TrimSpace(*e.Title) == "" {
		return connectors.Issue{}, errors.New("give the issue a title")
	}
	body := map[string]any{"title": *e.Title, "labels": e.AddLabels}
	if e.Body != nil {
		body["body"] = *e.Body
	}
	if e.Assignees != nil {
		body["assignees"] = *e.Assignees
	}
	var i issue
	if err := a.call(ctx, s, http.MethodPost, "/repos/"+path+"/issues", body, &i); err != nil {
		return connectors.Issue{}, err
	}
	return i.view(false).Brief(), nil
}

func (a *Adapter) EditIssue(ctx context.Context, conn connectors.Connection, path string, number int, change bool, e connectors.IssueEdit) (connectors.Issue, error) {
	s, path, err := a.open(conn, path)
	if err != nil {
		return connectors.Issue{}, err
	}
	// Pull requests are issues too, for their state, labels and assignees.
	base := "/repos/" + path + "/issues/" + strconv.Itoa(number)
	patch := map[string]any{}
	if e.Title != nil {
		patch["title"] = *e.Title
	}
	if e.Body != nil {
		patch["body"] = *e.Body
	}
	if e.State != "" {
		patch["state"] = e.State
	}
	if e.Assignees != nil {
		patch["assignees"] = *e.Assignees
	}
	if len(patch) > 0 {
		if err := a.call(ctx, s, http.MethodPatch, base, patch, nil); err != nil {
			return connectors.Issue{}, err
		}
	}
	if len(e.AddLabels) > 0 {
		if err := a.call(ctx, s, http.MethodPost, base+"/labels", map[string]any{"labels": e.AddLabels}, nil); err != nil {
			return connectors.Issue{}, err
		}
	}
	for _, l := range e.RemoveLabels {
		// A label it did not have is no error: it is gone either way.
		err := a.call(ctx, s, http.MethodDelete, base+"/labels/"+url.PathEscape(l), nil, nil)
		if err != nil && web.Status(err) != http.StatusNotFound {
			return connectors.Issue{}, err
		}
	}
	var i issue
	if err := a.call(ctx, s, http.MethodGet, base, nil, &i); err != nil {
		return connectors.Issue{}, err
	}
	return i.view(change).Brief(), nil
}

func (a *Adapter) Review(ctx context.Context, conn connectors.Connection, path string, number int, verdict, body string) error {
	s, path, err := a.open(conn, path)
	if err != nil {
		return err
	}
	event, ok := map[string]string{"approve": "APPROVE", "request_changes": "REQUEST_CHANGES", "comment": "COMMENT"}[verdict]
	if !ok {
		return errors.New("verdict is approve, request_changes or comment")
	}
	if event != "APPROVE" && strings.TrimSpace(body) == "" {
		return errors.New("say what to change, or what you think, in the body")
	}
	err = a.call(ctx, s, http.MethodPost, "/repos/"+path+"/pulls/"+strconv.Itoa(number)+"/reviews",
		map[string]string{"event": event, "body": body}, nil)
	if web.Status(err) == http.StatusUnprocessableEntity && event != "COMMENT" {
		return fmt.Errorf("GitHub refused the review; no one may approve or ask for changes to their own pull request (%w)", err)
	}
	return err
}

func (a *Adapter) Checks(ctx context.Context, conn connectors.Connection, path, branch string, change int) (connectors.Checks, error) {
	s, path, err := a.open(conn, path)
	if err != nil {
		return connectors.Checks{}, err
	}
	sha, err := a.headOf(ctx, s, path, branch, change)
	if err != nil {
		return connectors.Checks{}, err
	}
	var runs struct {
		CheckRuns []struct {
			ID         int64  `json:"id"`
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
		} `json:"check_runs"`
	}
	if err := a.call(ctx, s, http.MethodGet, "/repos/"+path+"/commits/"+sha+"/check-runs?per_page=100", nil, &runs); err != nil {
		return connectors.Checks{}, err
	}
	// Some CI reports through commit statuses instead.
	var status struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			TargetURL string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := a.call(ctx, s, http.MethodGet, "/repos/"+path+"/commits/"+sha+"/status", nil, &status); err != nil {
		return connectors.Checks{}, err
	}
	out := connectors.Checks{Commit: sha, Checks: []connectors.Check{}}
	logs := 0
	for _, r := range runs.CheckRuns {
		c := connectors.Check{Name: r.Name, URL: r.HTMLURL, State: runState(r.Status, r.Conclusion)}
		if c.State == "failure" && logs < connectors.MaxFailedLogs {
			// Actions' jobs share their check run's id; other apps' runs
			// have no log here.
			if log, err := a.jobLog(ctx, s, path, r.ID); err == nil {
				c.Log, logs = log, logs+1
			}
		}
		out.Checks = append(out.Checks, c)
	}
	for _, st := range status.Statuses {
		state := st.State
		if state == "error" {
			state = "failure"
		}
		out.Checks = append(out.Checks, connectors.Check{Name: st.Context, State: state, URL: st.TargetURL})
	}
	out.State = connectors.Overall(out.Checks)
	return out, nil
}

// runState is a check run's state as the tools say it.
func runState(status, conclusion string) string {
	switch {
	case status != "completed":
		return "pending"
	case conclusion == "failure" || conclusion == "timed_out" || conclusion == "cancelled" || conclusion == "action_required":
		return "failure"
	}
	return "success"
}

// headOf is the commit a pull request's branch, or a branch, is at.
func (a *Adapter) headOf(ctx context.Context, s settings, path, branch string, change int) (string, error) {
	if change > 0 {
		var pr struct {
			Head struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if err := a.call(ctx, s, http.MethodGet, "/repos/"+path+"/pulls/"+strconv.Itoa(change), nil, &pr); err != nil {
			return "", err
		}
		return pr.Head.SHA, nil
	}
	if strings.TrimSpace(branch) == "" {
		return "", errors.New("give a branch, or the number of a pull request")
	}
	var c struct {
		SHA string `json:"sha"`
	}
	if err := a.call(ctx, s, http.MethodGet, "/repos/"+path+"/commits/"+url.PathEscape(branch), nil, &c); err != nil {
		return "", err
	}
	return c.SHA, nil
}

// jobLog is the end of an Actions job's log. GitHub answers with a link to
// it on another server, which is fetched without the token.
func (a *Adapter) jobLog(ctx context.Context, s settings, path string, job int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.api+"/repos/"+path+"/actions/jobs/"+strconv.FormatInt(job, 10)+"/logs", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := a.logs.Do(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	link := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(link, "https://") {
		return "", fmt.Errorf("no log: GitHub answered %s", resp.Status)
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", err
	}
	resp, err = a.logs.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("no log: %s", resp.Status)
	}
	// Only the end is kept, so a long log is read through, within bounds.
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return "", err
	}
	return connectors.LogTail(b), nil
}

// noRedirects is a client that returns a redirect rather than follow it.
func noRedirects(opts connectors.Options) *http.Client {
	c := *web.Client(opts)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}
