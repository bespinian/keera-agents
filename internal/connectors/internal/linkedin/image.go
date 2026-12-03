package linkedin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// ImageParams are a post's parameters for an image from the agent's
// workspace, which a tool takes with Files "image".
const ImageParams = `"image": {"type": "array", "items": {"type": "string"}, "maxItems": 1,
	"description": "The path of one image in your workspace to post, such as out/chart.png: JPEG, PNG or GIF, up to 3 MiB."},
"image_alt": {"type": "string", "description": "What the image shows, for people who cannot see it."}`

// Image is a post's image, as the runtime sends it.
type Image struct {
	Files []connectors.Upload `json:"image"`
	Alt   string              `json:"image_alt"`
}

// One is the image, or nil when there is none.
func (i Image) One() (*connectors.Upload, error) {
	switch len(i.Files) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, errors.New("a post takes one image")
	}
	f := i.Files[0]
	switch connectors.UploadType(f.Name) {
	case "image/jpeg", "image/png", "image/gif":
		return &f, nil
	}
	return nil, fmt.Errorf("%s is not a JPEG, PNG or GIF image", web.Short(f.Name, 80))
}

// UploadImage uploads an image for owner, a person or a page, with the
// versioned Images API, and returns its urn:li:image.
func (c *Client) UploadImage(ctx context.Context, conn connectors.Connection, owner string, img connectors.Upload) (string, error) {
	var r struct {
		Value struct {
			UploadURL string `json:"uploadUrl"`
			Image     string `json:"image"`
		} `json:"value"`
	}
	in := map[string]any{"initializeUploadRequest": map[string]string{"owner": owner}}
	if _, err := c.Call(ctx, conn, http.MethodPost, "/rest/images?action=initializeUpload", in, &r); err != nil {
		return "", fmt.Errorf("starting the image's upload: %w", err)
	}
	if r.Value.Image == "" {
		return "", errors.New("LinkedIn gave no image to upload to")
	}
	return r.Value.Image, c.put(ctx, conn, r.Value.UploadURL, img.Data)
}

// RegisterImage uploads an image for a person with the older Assets API,
// which ugcPosts takes, and returns its urn:li:digitalmediaAsset.
func (c *Client) RegisterImage(ctx context.Context, conn connectors.Connection, owner string, img connectors.Upload) (string, error) {
	var r struct {
		Value struct {
			Asset           string `json:"asset"`
			UploadMechanism struct {
				Request struct {
					UploadURL string `json:"uploadUrl"`
				} `json:"com.linkedin.digitalmedia.uploading.MediaUploadHttpRequest"`
			} `json:"uploadMechanism"`
		} `json:"value"`
	}
	in := map[string]any{"registerUploadRequest": map[string]any{
		"recipes": []string{"urn:li:digitalmediaRecipe:feedshare-image"},
		"owner":   owner,
		"serviceRelationships": []any{map[string]string{
			"relationshipType": "OWNER", "identifier": "urn:li:userGeneratedContent",
		}},
	}}
	if _, err := c.Call(ctx, conn, http.MethodPost, "/v2/assets?action=registerUpload", in, &r); err != nil {
		return "", fmt.Errorf("starting the image's upload: %w", err)
	}
	if r.Value.Asset == "" {
		return "", errors.New("LinkedIn gave no image to upload to")
	}
	return r.Value.Asset, c.put(ctx, conn, r.Value.UploadMechanism.Request.UploadURL, img.Data)
}

// put uploads data to where LinkedIn said. The token goes with it, so only
// to LinkedIn's own servers.
func (c *Client) put(ctx context.Context, conn connectors.Connection, to string, data []byte) error {
	u, err := url.Parse(to)
	api, _ := url.Parse(c.api)
	linkedIn := err == nil && u.Scheme == "https" && (u.Hostname() == "linkedin.com" || strings.HasSuffix(u.Hostname(), ".linkedin.com"))
	if err != nil || !linkedIn && u.Host != api.Host {
		return fmt.Errorf("LinkedIn gave an upload address that is not its own: %s", web.Short(to, 80))
	}
	tok, err := Token(conn)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, to, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := web.Send(c.hc, req, "LinkedIn", func(status int, b []byte) error {
		return c.refused(conn, fail(status, b))
	})
	if err != nil {
		return fmt.Errorf("uploading the image: %w", err)
	}
	_ = resp.Body.Close()
	return nil
}
