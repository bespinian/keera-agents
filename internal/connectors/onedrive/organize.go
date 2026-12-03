package onedrive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// sendJSON makes a request with a JSON body and reads its JSON answer.
func (a *Adapter) sendJSON(ctx context.Context, s settings, method, u string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	b, err := a.call(ctx, s, method, u, bytes.NewReader(body), "application/json", 1<<20)
	if err != nil || out == nil {
		return err
	}
	return web.Decode(b, "Microsoft Graph", out)
}

func (a *Adapter) Bin() string {
	return "to the site's recycle bin, where a person can restore it for 93 days"
}

// parentID is a folder's item id. Graph takes the root's own id as a
// parent, not the word root.
func (a *Adapter) parentID(ctx context.Context, s settings, folder string) (string, error) {
	id, err := itemID(folder)
	if err != nil || id != "root" {
		return id, err
	}
	var it item
	if err := a.getJSON(ctx, s, a.driveURL(s, "/root", url.Values{"$select": {"id"}}), &it); err != nil {
		return "", fmt.Errorf("onedrive: finding the drive's root: %w", err)
	}
	return it.ID, nil
}

func (a *Adapter) Move(ctx context.Context, conn connectors.Connection, id, folder, name string) (connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, err
	}
	iid, err := itemID(id)
	if err != nil || iid == "root" {
		return connectors.File{}, fmt.Errorf("%q is not a file", web.Short(id, 80))
	}
	patch := map[string]any{}
	if folder != "" {
		to, err := a.parentID(ctx, s, folder)
		if err != nil {
			return connectors.File{}, err
		}
		patch["parentReference"] = map[string]string{"id": to}
	}
	if name != "" {
		patch["name"] = name
	}
	var it item
	u := a.driveURL(s, "/items/"+url.PathEscape(iid), url.Values{"$select": {itemFields}})
	if err := a.sendJSON(ctx, s, http.MethodPatch, u, patch, &it); err != nil {
		if web.Status(err) == http.StatusConflict {
			return connectors.File{}, fmt.Errorf("onedrive: the folder has a file of that name already (%w)", err)
		}
		return connectors.File{}, fmt.Errorf("onedrive: moving the file: %w", err)
	}
	return it.file(), nil
}

// Delete puts the item in the site's recycle bin.
func (a *Adapter) Delete(ctx context.Context, conn connectors.Connection, id string) error {
	s, err := settingsOf(conn)
	if err != nil {
		return err
	}
	iid, err := itemID(id)
	if err != nil || iid == "root" {
		return fmt.Errorf("%q is not a file", web.Short(id, 80))
	}
	if _, err := a.call(ctx, s, http.MethodDelete, a.driveURL(s, "/items/"+url.PathEscape(iid), nil), nil, "", 1<<20); err != nil {
		return fmt.Errorf("onedrive: deleting the file: %w", err)
	}
	return nil
}

func (a *Adapter) MakeFolder(ctx context.Context, conn connectors.Connection, folder, name string) (connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, err
	}
	parent, err := itemID(folder)
	if err != nil {
		return connectors.File{}, err
	}
	body := map[string]any{"name": name, "folder": map[string]any{}, "@microsoft.graph.conflictBehavior": "fail"}
	var it item
	u := a.driveURL(s, "/items/"+url.PathEscape(parent)+"/children", url.Values{"$select": {itemFields}})
	if err := a.sendJSON(ctx, s, http.MethodPost, u, body, &it); err != nil {
		if web.Status(err) == http.StatusConflict {
			return connectors.File{}, fmt.Errorf("onedrive: there is a folder of that name already (%w)", err)
		}
		return connectors.File{}, fmt.Errorf("onedrive: making the folder: %w", err)
	}
	return it.file(), nil
}
