package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace"
)

// sendJSON makes a request with a JSON body and reads its JSON answer.
func (a *Adapter) sendJSON(ctx context.Context, s settings, method, path string, q url.Values, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	b, err := a.call(ctx, s, method, path, q, bytes.NewReader(body), "application/json", 8<<20)
	if err != nil || out == nil {
		return err
	}
	return web.Decode(b, "Google Drive", out)
}

func (a *Adapter) Bin() string {
	return "to Drive's bin, where a person can restore it for 30 days"
}

func (a *Adapter) Move(ctx context.Context, conn connectors.Connection, id, folder, name string) (connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, err
	}
	if !workspace.ValidID.MatchString(id) {
		return connectors.File{}, fmt.Errorf("%q is not a Drive id", web.Short(id, 80))
	}
	q := url.Values{"supportsAllDrives": {"true"}, "fields": {fileFields}}
	if folder != "" {
		to, err := s.root(folder)
		if err != nil {
			return connectors.File{}, err
		}
		var cur driveFile
		if err := a.getJSON(ctx, s, "/drive/v3/files/"+id, url.Values{"fields": {"parents"}, "supportsAllDrives": {"true"}}, &cur); err != nil {
			return connectors.File{}, fmt.Errorf("gdrive: reading the file: %w", err)
		}
		q.Set("addParents", to)
		q.Set("removeParents", strings.Join(cur.Parents, ","))
	}
	meta := map[string]any{}
	if name != "" {
		meta["name"] = name
	}
	var f driveFile
	if err := a.sendJSON(ctx, s, http.MethodPatch, "/drive/v3/files/"+id, q, meta, &f); err != nil {
		return connectors.File{}, fmt.Errorf("gdrive: moving the file: %w", err)
	}
	return f.file(), nil
}

// Delete puts the file in the bin. Drive empties it after 30 days.
func (a *Adapter) Delete(ctx context.Context, conn connectors.Connection, id string) error {
	s, err := settingsOf(conn)
	if err != nil {
		return err
	}
	if !workspace.ValidID.MatchString(id) {
		return fmt.Errorf("%q is not a Drive id", web.Short(id, 80))
	}
	err = a.sendJSON(ctx, s, http.MethodPatch, "/drive/v3/files/"+id, url.Values{"supportsAllDrives": {"true"}}, map[string]bool{"trashed": true}, nil)
	if web.Status(err) == http.StatusForbidden {
		return fmt.Errorf("gdrive: %s may not delete the file; in a shared drive, that takes the role Content manager (%w)",
			conn.Who("the service account"), err)
	}
	if err != nil {
		return fmt.Errorf("gdrive: deleting the file: %w", err)
	}
	return nil
}

func (a *Adapter) MakeFolder(ctx context.Context, conn connectors.Connection, folder, name string) (connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, err
	}
	parent, err := s.root(folder)
	if err != nil {
		return connectors.File{}, err
	}
	var f driveFile
	meta := map[string]any{"name": name, "mimeType": folderType, "parents": []string{parent}}
	if err := a.sendJSON(ctx, s, http.MethodPost, "/drive/v3/files", url.Values{"supportsAllDrives": {"true"}, "fields": {fileFields}}, meta, &f); err != nil {
		return connectors.File{}, fmt.Errorf("gdrive: making the folder: %w", err)
	}
	return f.file(), nil
}

// Bounds on a search: the matches Drive is asked for, those returned, and
// how far up a match's folders are followed to see it is inside the folder.
const (
	searchAsk   = 100
	searchKeep  = 25
	searchDepth = 20
)

// Search finds files by name and by the words in them. Drive searches a
// whole drive, so each match is kept only if it is inside folder, which is
// found by following its folders up.
func (a *Adapter) Search(ctx context.Context, conn connectors.Connection, folder, query string) ([]connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return nil, err
	}
	top, err := s.root(folder)
	if err != nil {
		return nil, err
	}
	if top == "root" {
		var r driveFile
		if err := a.getJSON(ctx, s, "/drive/v3/files/root", url.Values{"fields": {"id"}}, &r); err != nil {
			return nil, fmt.Errorf("gdrive: finding My Drive: %w", err)
		}
		top = r.ID
	}
	words := workspace.Quote(strings.TrimSpace(query))
	q := s.listQuery(fmt.Sprintf("(name contains '%s' or fullText contains '%s') and trashed = false", words, words))
	q.Set("fields", "files("+fileFields+",parents)")
	q.Set("pageSize", fmt.Sprint(searchAsk))
	var r struct {
		Files []driveFile `json:"files"`
	}
	if err := a.getJSON(ctx, s, "/drive/v3/files", q, &r); err != nil {
		return nil, fmt.Errorf("gdrive: searching: %w", err)
	}
	inside := map[string]bool{top: true}
	out := []connectors.File{}
	for _, f := range r.Files {
		if len(out) == searchKeep {
			break
		}
		ok, err := a.under(ctx, s, f.Parents, top, inside)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, f.file())
		}
	}
	return out, nil
}

// under reports whether a file with these parents is inside top, and notes
// what it learns of each folder in inside.
func (a *Adapter) under(ctx context.Context, s settings, parents []string, top string, inside map[string]bool) (bool, error) {
	if s.drive != "" && top == s.drive {
		// The search was of that drive only.
		return true, nil
	}
	var path []string
	for range searchDepth {
		if len(parents) == 0 {
			break
		}
		p := parents[0]
		if known, ok := inside[p]; ok {
			for _, id := range path {
				inside[id] = known
			}
			return known, nil
		}
		path = append(path, p)
		var f driveFile
		if err := a.getJSON(ctx, s, "/drive/v3/files/"+p, url.Values{"fields": {"parents"}, "supportsAllDrives": {"true"}}, &f); err != nil {
			if web.Status(err) == http.StatusNotFound {
				break
			}
			return false, err
		}
		parents = f.Parents
	}
	for _, id := range path {
		inside[id] = false
	}
	return false, nil
}
