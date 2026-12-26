// Package nyxd is a client for the parts of nyxd's control API that the CRI
// server needs.
package nyxd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// maxResponse bounds what is read from the daemon.
const maxResponse = 32 << 20

// Error is an error status from the daemon.
type Error struct {
	Code    int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("nyxd: %s (HTTP %d)", e.Message, e.Code) }

// Client talks to nyxd over its Unix socket.
type Client struct{ http *http.Client }

// New returns a client for the daemon listening on socket.
func New(socket string) *Client {
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}}
}

// Info is the part of GET /v1/info used here.
type Info struct {
	ServerVersion string `json:"server_version"`
	Mode          string `json:"mode"`
	BaseDir       string `json:"base_dir"`
	CgroupV2      bool   `json:"cgroup_v2"`
}

// Image describes a stored image.
type Image struct {
	Ref        string `json:"ref"`
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
	Size       int64  `json:"size"`
	User       string `json:"user"`
}

// Info returns facts about the daemon.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var out Info
	return out, c.do(ctx, http.MethodGet, "/v1/info", nil, &out)
}

// Images lists the stored images.
func (c *Client) Images(ctx context.Context) ([]Image, error) {
	var out struct {
		Images  []string `json:"images"`
		Details []Image  `json:"details"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/images?details=1", nil, &out); err != nil {
		return nil, err
	}
	if len(out.Images) > 0 && out.Details == nil {
		return nil, fmt.Errorf("nyxd does not report image details: upgrade it to the version of nyxd-cri")
	}
	return out.Details, nil
}

// ImageID resolves a reference to the ID of a stored image. A missing image
// is an *Error with code 404.
func (c *Client) ImageID(ctx context.Context, ref string) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	return out.ID, c.do(ctx, http.MethodGet, "/v1/images/inspect?ref="+url.QueryEscape(ref), nil, &out)
}

// Pull pulls ref; empty credentials pull anonymously.
func (c *Client) Pull(ctx context.Context, ref, username, password string) error {
	return c.do(ctx, http.MethodPost, "/v1/images/pull",
		map[string]string{"ref": ref, "username": username, "password": password}, nil)
}

// RemoveImage removes one reference, and the layers nothing else uses.
func (c *Client) RemoveImage(ctx context.Context, ref string) error {
	return c.do(ctx, http.MethodPost, "/v1/images/remove", map[string]string{"ref": ref}, nil)
}

// ImageBytes is the disk space images take.
func (c *Client) ImageBytes(ctx context.Context) (uint64, error) {
	var out struct {
		Categories []struct {
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"categories"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/system/df", nil, &out); err != nil {
		return 0, err
	}
	for _, cat := range out.Categories {
		if cat.Type == "images" && cat.Size >= 0 {
			return uint64(cat.Size), nil
		}
	}
	return 0, fmt.Errorf("nyxd reported no image disk use")
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://nyxd"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return fmt.Errorf("read nyxd response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return &Error{Code: resp.StatusCode, Message: strings.TrimSpace(string(b[:min(len(b), 1024)]))}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("decode nyxd response to %s: %w", path, err)
	}
	return nil
}
